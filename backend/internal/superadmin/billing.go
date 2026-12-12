package superadmin

// Биллинг во внутренней админке: очередь заявок «я оплатил», подтверждение
// поступлений и сводка по деньгам. Никакой платёжной интеграции: суперадмин
// сверяет перевод по коду точки и только тогда двигает paid_until.

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/Incept10n/coffeely/backend/internal/billing"
	"github.com/Incept10n/coffeely/backend/internal/httpx"
)

var (
	ErrPaymentNotFound   = httpx.NewError(404, "payment_not_found", "заявка не найдена")
	ErrPaymentNotClaimed = httpx.NewError(409, "payment_not_claimed", "заявка уже обработана")
	ErrBadMonths         = httpx.NewError(400, "bad_months", "период должен быть от 1 до 12 месяцев")
)

// BillingPayment — заявка или подтверждённый платёж для внутренней админки.
type BillingPayment struct {
	ID          string `json:"id"`
	PointID     string `json:"point_id"`
	PointTitle  string `json:"point_title"`
	OwnerEmail  string `json:"owner_email"`
	AmountMinor int64  `json:"amount_minor"`
	PeriodStart string `json:"period_start"`
	PeriodEnd   string `json:"period_end"`
	Status      string `json:"status"`
	Code        string `json:"code"`
	Comment     string `json:"comment"`
	ReceiptNo   string `json:"receipt_no"`
	ReviewNote  string `json:"review_note"`
	ClaimedAt   string `json:"claimed_at"`
	ReviewedAt  string `json:"reviewed_at"`
}

// BillingSummary — сводка по платформе.
type BillingSummary struct {
	PriceMinor      int64 `json:"price_minor"`
	PointsActive    int   `json:"points_active"`
	PointsTrial     int   `json:"points_trial"`
	PointsGrace     int   `json:"points_grace"`
	PointsSuspended int   `json:"points_suspended"`
	PointsFree      int   `json:"points_free"`
	Claimed         int   `json:"claimed"`
	Overdue         int   `json:"overdue"`
	MRRMinor        int64 `json:"mrr_minor"`
}

// BillingData — ответ GET /internal/admin/billing.
type BillingData struct {
	Summary  BillingSummary         `json:"summary"`
	Payments []BillingPayment       `json:"payments"`
	Points   []billing.PointBilling `json:"points"`
}

const billingPaymentColumns = `
	pm.id, pm.point_id, p.title, u.email::text, pm.amount_minor,
	pm.period_start::text, pm.period_end::text, pm.status, pm.code,
	pm.comment, pm.receipt_no, pm.review_note,
	pm.claimed_at::text, COALESCE(pm.reviewed_at::text, '')`

func scanBillingPayment(row pgx.Row) (BillingPayment, error) {
	var p BillingPayment
	err := row.Scan(&p.ID, &p.PointID, &p.PointTitle, &p.OwnerEmail, &p.AmountMinor,
		&p.PeriodStart, &p.PeriodEnd, &p.Status, &p.Code,
		&p.Comment, &p.ReceiptNo, &p.ReviewNote,
		&p.ClaimedAt, &p.ReviewedAt)
	return p, err
}

// BillingSummaryRead считает статусы точек и деньги.
func (s *Store) BillingSummaryRead(ctx context.Context) (BillingSummary, error) {
	var out BillingSummary
	out.PriceMinor = billing.PriceMinor
	err := s.pool.QueryRow(ctx, `
		SELECT
			COUNT(*) FILTER (WHERE owner_id IS NOT NULL AND status = 'active'),
			COUNT(*) FILTER (WHERE owner_id IS NOT NULL AND status = 'trial'),
			COUNT(*) FILTER (WHERE owner_id IS NOT NULL AND status = 'grace'),
			COUNT(*) FILTER (WHERE owner_id IS NOT NULL AND status = 'suspended'),
			COUNT(*) FILTER (WHERE owner_id IS NULL)
		FROM (
			SELECT p.owner_id, `+billing.StatusExpr("p")+` AS status
			FROM points p WHERE p.deleted_at IS NULL
		) t`).Scan(&out.PointsActive, &out.PointsTrial, &out.PointsGrace,
		&out.PointsSuspended, &out.PointsFree)
	if err != nil {
		return out, fmt.Errorf("superadmin: billing summary: %w", err)
	}
	out.MRRMinor = int64(out.PointsActive) * billing.PriceMinor
	out.Overdue = out.PointsGrace + out.PointsSuspended
	if err := s.pool.QueryRow(ctx,
		`SELECT COUNT(*) FROM payments WHERE status = 'claimed'`).Scan(&out.Claimed); err != nil {
		return out, fmt.Errorf("superadmin: claimed count: %w", err)
	}
	return out, nil
}

// BillingPayments — заявки в выбранном статусе (claimed/confirmed/rejected/all).
func (s *Store) BillingPayments(ctx context.Context, status string) ([]BillingPayment, error) {
	where := ""
	args := []any{}
	if status != "" && status != "all" {
		where = "WHERE pm.status = $1"
		args = append(args, status)
	}
	rows, err := s.pool.Query(ctx, `
		SELECT `+billingPaymentColumns+`
		FROM payments pm
		JOIN points p ON p.id = pm.point_id
		JOIN users u ON u.id = pm.owner_id
		`+where+`
		ORDER BY pm.claimed_at DESC
		LIMIT 200`, args...)
	if err != nil {
		return nil, fmt.Errorf("superadmin: billing payments: %w", err)
	}
	defer rows.Close()
	out := []BillingPayment{}
	for rows.Next() {
		p, err := scanBillingPayment(rows)
		if err != nil {
			return nil, fmt.Errorf("superadmin: billing payments scan: %w", err)
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// BillingPoints — все точки с владельцем и состоянием оплаты.
func (s *Store) BillingPoints(ctx context.Context) ([]billing.PointBilling, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT `+billing.PointColumns("p")+`
		FROM points p
		WHERE p.owner_id IS NOT NULL AND p.deleted_at IS NULL
		ORDER BY p.paid_until NULLS FIRST, p.title`)
	if err != nil {
		return nil, fmt.Errorf("superadmin: billing points: %w", err)
	}
	defer rows.Close()
	out := []billing.PointBilling{}
	for rows.Next() {
		p, err := billing.ScanPointBilling(rows)
		if err != nil {
			return nil, fmt.Errorf("superadmin: billing points scan: %w", err)
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// ConfirmPayment — сверено: ставим статус confirmed и двигаем paid_until.
func (s *Store) ConfirmPayment(ctx context.Context, paymentID, receiptNo, note string) (BillingPayment, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return BillingPayment{}, fmt.Errorf("superadmin: confirm tx: %w", err)
	}
	defer tx.Rollback(ctx)

	var pointID string
	var periodEnd time.Time
	err = tx.QueryRow(ctx, `
		UPDATE payments
		SET status = 'confirmed', receipt_no = $2, review_note = $3,
		    reviewed_by = 'internal', reviewed_at = now()
		WHERE id = $1 AND status = 'claimed'
		RETURNING point_id, period_end`,
		paymentID, strings.TrimSpace(receiptNo), strings.TrimSpace(note)).Scan(&pointID, &periodEnd)
	if errors.Is(err, pgx.ErrNoRows) {
		return BillingPayment{}, ErrPaymentNotClaimed
	}
	if err != nil {
		return BillingPayment{}, fmt.Errorf("superadmin: confirm payment: %w", err)
	}
	if err := settlePoint(ctx, tx, pointID, periodEnd); err != nil {
		return BillingPayment{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return BillingPayment{}, fmt.Errorf("superadmin: confirm commit: %w", err)
	}
	return s.paymentByID(ctx, paymentID)
}

// RejectPayment — заявка отклонена (не нашли перевод, ошибка суммы).
func (s *Store) RejectPayment(ctx context.Context, paymentID, note string) (BillingPayment, error) {
	ct, err := s.pool.Exec(ctx, `
		UPDATE payments
		SET status = 'rejected', review_note = $2, reviewed_by = 'internal', reviewed_at = now()
		WHERE id = $1 AND status = 'claimed'`, paymentID, strings.TrimSpace(note))
	if err != nil {
		return BillingPayment{}, fmt.Errorf("superadmin: reject payment: %w", err)
	}
	if ct.RowsAffected() == 0 {
		return BillingPayment{}, ErrPaymentNotClaimed
	}
	return s.paymentByID(ctx, paymentID)
}

// GrantPayment — ручная отметка без заявки: владелец заплатил, но не нажал
// «Я оплатил». Всегда с автором (internal) и номером чека — это аудит.
func (s *Store) GrantPayment(ctx context.Context, pointID string, months int, receiptNo, note string) (BillingPayment, error) {
	if months < 1 || months > 12 {
		return BillingPayment{}, ErrBadMonths
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return BillingPayment{}, fmt.Errorf("superadmin: grant tx: %w", err)
	}
	defer tx.Rollback(ctx)

	var ownerID, code string
	var paidUntil pgtype.Date
	var trialEnds pgtype.Timestamptz
	err = tx.QueryRow(ctx, `
		SELECT owner_id, payment_code, paid_until, trial_ends_at
		FROM points
		WHERE id = $1 AND owner_id IS NOT NULL AND deleted_at IS NULL
		FOR UPDATE`, pointID).Scan(&ownerID, &code, &paidUntil, &trialEnds)
	if errors.Is(err, pgx.ErrNoRows) {
		return BillingPayment{}, ErrPointNotFound
	}
	if err != nil {
		return BillingPayment{}, fmt.Errorf("superadmin: grant point: %w", err)
	}

	var paidPtr, trialPtr *time.Time
	if paidUntil.Valid {
		t := paidUntil.Time
		paidPtr = &t
	}
	if trialEnds.Valid {
		t := trialEnds.Time
		trialPtr = &t
	}
	start, end := billing.NextPeriod(paidPtr, trialPtr, time.Now())
	if months > 1 {
		end = start.AddDate(0, months, -1)
	}

	var paymentID string
	if err := tx.QueryRow(ctx, `
		INSERT INTO payments (point_id, owner_id, amount_minor, period_start, period_end,
		                      status, code, receipt_no, review_note, reviewed_by, reviewed_at)
		VALUES ($1, $2, $3, $4, $5, 'confirmed', $6, $7, $8, 'internal', now())
		RETURNING id`,
		pointID, ownerID, billing.PriceMinor*int64(months), start, end,
		code, strings.TrimSpace(receiptNo), strings.TrimSpace(note)).Scan(&paymentID); err != nil {
		return BillingPayment{}, fmt.Errorf("superadmin: grant insert: %w", err)
	}
	if err := settlePoint(ctx, tx, pointID, end); err != nil {
		return BillingPayment{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return BillingPayment{}, fmt.Errorf("superadmin: grant commit: %w", err)
	}
	return s.paymentByID(ctx, paymentID)
}

// settlePoint двигает paid_until вперёд, но не назад: если точка уже оплачена
// дальше, подтверждение старой заявки период не сокращает.
func settlePoint(ctx context.Context, tx pgx.Tx, pointID string, periodEnd time.Time) error {
	if _, err := tx.Exec(ctx, `
		UPDATE points
		SET paid_until = GREATEST(COALESCE(paid_until, $2::date), $2::date)
		WHERE id = $1`, pointID, periodEnd); err != nil {
		return fmt.Errorf("superadmin: settle point: %w", err)
	}
	return nil
}

func (s *Store) paymentByID(ctx context.Context, id string) (BillingPayment, error) {
	p, err := scanBillingPayment(s.pool.QueryRow(ctx, `
		SELECT `+billingPaymentColumns+`
		FROM payments pm
		JOIN points p ON p.id = pm.point_id
		JOIN users u ON u.id = pm.owner_id
		WHERE pm.id = $1`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return BillingPayment{}, ErrPaymentNotFound
	}
	if err != nil {
		return BillingPayment{}, fmt.Errorf("superadmin: payment load: %w", err)
	}
	return p, nil
}

/* ------------------------------- HTTP ----------------------------------- */

// Billing — GET /internal/admin/billing?status=claimed.
func (h *Handlers) Billing(w http.ResponseWriter, r *http.Request) {
	status := r.URL.Query().Get("status")
	if status == "" {
		status = "claimed"
	}
	summary, err := h.store.BillingSummaryRead(r.Context())
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	payments, err := h.store.BillingPayments(r.Context(), status)
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	points, err := h.store.BillingPoints(r.Context())
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, BillingData{
		Summary: summary, Payments: payments, Points: points,
	})
}

type reviewPaymentRequest struct {
	ReceiptNo string `json:"receipt_no"`
	Note      string `json:"note"`
}

// ConfirmPayment — POST /internal/admin/payments/{id}/confirm.
func (h *Handlers) ConfirmPayment(w http.ResponseWriter, r *http.Request) {
	req, err := httpx.ReadJSON[reviewPaymentRequest](r)
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	p, err := h.store.ConfirmPayment(r.Context(), r.PathValue("id"), req.ReceiptNo, req.Note)
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, p)
}

// RejectPayment — POST /internal/admin/payments/{id}/reject.
func (h *Handlers) RejectPayment(w http.ResponseWriter, r *http.Request) {
	req, err := httpx.ReadJSON[reviewPaymentRequest](r)
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	p, err := h.store.RejectPayment(r.Context(), r.PathValue("id"), req.Note)
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, p)
}

type grantPaymentRequest struct {
	Months    int    `json:"months"`
	ReceiptNo string `json:"receipt_no"`
	Note      string `json:"note"`
}

// GrantPayment — POST /internal/admin/points/{id}/grant: ручная отметка.
func (h *Handlers) GrantPayment(w http.ResponseWriter, r *http.Request) {
	req, err := httpx.ReadJSON[grantPaymentRequest](r)
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	if req.Months == 0 {
		req.Months = 1
	}
	p, err := h.store.GrantPayment(r.Context(), r.PathValue("id"), req.Months, req.ReceiptNo, req.Note)
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusCreated, p)
}
