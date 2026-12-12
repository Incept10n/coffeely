package admin

// Биллинг в кабинете владельца: статус точки, запуск пробного месяца, код
// платежа и заявка «Я оплатил». Деньги приходят вручную, подтверждает их
// суперадмин во внутренней админке — здесь только сторона владельца.

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/Incept10n/coffeely/backend/internal/auth"
	"github.com/Incept10n/coffeely/backend/internal/billing"
	"github.com/Incept10n/coffeely/backend/internal/httpx"
)

var (
	ErrPointNotApproved = httpx.NewError(409, "point_not_approved",
		"точка ещё не подтверждена — пробный период доступен после проверки адреса")
	ErrTrialUsed = httpx.NewError(409, "trial_already_used",
		"пробный период по этой точке уже использован")
)

// BillingDetails — реквизиты для ручного перевода. Приходят из env, чтобы
// смена карты не требовала пересборки.
type BillingDetails struct {
	Card       string `json:"card"`
	CardHolder string `json:"card_holder"`
	Contact    string `json:"contact"`
	PriceMinor int64  `json:"price_minor"`
}

// Payment — заявка на оплату. code — снимок кода точки на момент заявки.
type Payment struct {
	ID          string `json:"id"`
	PointID     string `json:"point_id"`
	PointTitle  string `json:"point_title"`
	AmountMinor int64  `json:"amount_minor"`
	PeriodStart string `json:"period_start"`
	PeriodEnd   string `json:"period_end"`
	Status      string `json:"status"`
	Code        string `json:"code"`
	Comment     string `json:"comment"`
	ReceiptNo   string `json:"receipt_no,omitempty"`
	ReviewNote  string `json:"review_note,omitempty"`
	ClaimedAt   string `json:"claimed_at"`
	ReviewedAt  string `json:"reviewed_at,omitempty"`
}

// BillingOverview — ответ кабинета: реквизиты, точки и история платежей.
type BillingOverview struct {
	BillingDetails
	Points   []billing.PointBilling `json:"points"`
	Payments []Payment              `json:"payments"`
}

func (s *Store) billingPoint(ctx context.Context, ownerID, pointID string) (billing.PointBilling, error) {
	p, err := billing.ScanPointBilling(s.pool.QueryRow(ctx, `
		SELECT `+billing.PointColumns("p")+`
		FROM points p
		WHERE p.id = $1 AND p.owner_id = $2 AND p.deleted_at IS NULL`, pointID, ownerID))
	if errors.Is(err, pgx.ErrNoRows) {
		return billing.PointBilling{}, ErrPointNotFound
	}
	if err != nil {
		return billing.PointBilling{}, fmt.Errorf("admin: billing point: %w", err)
	}
	return p, nil
}

// BillingPoints — все точки владельца с состоянием оплаты.
func (s *Store) BillingPoints(ctx context.Context, ownerID string) ([]billing.PointBilling, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT `+billing.PointColumns("p")+`
		FROM points p
		WHERE p.owner_id = $1 AND p.deleted_at IS NULL
		ORDER BY p.created_at`, ownerID)
	if err != nil {
		return nil, fmt.Errorf("admin: billing points: %w", err)
	}
	defer rows.Close()
	out := []billing.PointBilling{}
	for rows.Next() {
		p, err := billing.ScanPointBilling(rows)
		if err != nil {
			return nil, fmt.Errorf("admin: billing points scan: %w", err)
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// OwnerPayments — история заявок владельца.
func (s *Store) OwnerPayments(ctx context.Context, ownerID string) ([]Payment, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT pm.id, pm.point_id, p.title, pm.amount_minor,
		       pm.period_start::text, pm.period_end::text, pm.status, pm.code,
		       pm.comment, pm.receipt_no,
		       CASE WHEN pm.status = 'rejected' THEN pm.review_note ELSE '' END,
		       pm.claimed_at::text, COALESCE(pm.reviewed_at::text, '')
		FROM payments pm
		JOIN points p ON p.id = pm.point_id
		WHERE pm.owner_id = $1
		ORDER BY pm.claimed_at DESC
		LIMIT 100`, ownerID)
	if err != nil {
		return nil, fmt.Errorf("admin: owner payments: %w", err)
	}
	defer rows.Close()
	out := []Payment{}
	for rows.Next() {
		var p Payment
		if err := rows.Scan(&p.ID, &p.PointID, &p.PointTitle, &p.AmountMinor,
			&p.PeriodStart, &p.PeriodEnd, &p.Status, &p.Code,
			&p.Comment, &p.ReceiptNo, &p.ReviewNote,
			&p.ClaimedAt, &p.ReviewedAt); err != nil {
			return nil, fmt.Errorf("admin: owner payments scan: %w", err)
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// StartTrial запускает первый месяц по точке. Один раз на точку: факт
// использования лежит в billing_trials и переживает удаление/пересоздание.
func (s *Store) StartTrial(ctx context.Context, ownerID, pointID string) (billing.PointBilling, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return billing.PointBilling{}, fmt.Errorf("admin: trial tx: %w", err)
	}
	defer tx.Rollback(ctx)

	var verification string
	var used bool
	if err := tx.QueryRow(ctx, `
		SELECT verification_status,
		       EXISTS (SELECT 1 FROM billing_trials bt WHERE bt.point_id = points.id)
		         OR trial_ends_at IS NOT NULL
		FROM points
		WHERE id = $1 AND owner_id = $2 AND deleted_at IS NULL
		FOR UPDATE`, pointID, ownerID).Scan(&verification, &used); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return billing.PointBilling{}, ErrPointNotFound
		}
		return billing.PointBilling{}, fmt.Errorf("admin: trial point: %w", err)
	}
	if verification != "approved" {
		return billing.PointBilling{}, ErrPointNotApproved
	}
	if used {
		return billing.PointBilling{}, ErrTrialUsed
	}

	ends := time.Now().AddDate(0, 0, billing.TrialDays)
	if _, err := tx.Exec(ctx, `
		INSERT INTO billing_trials (point_id, owner_id, ends_at)
		VALUES ($1, $2, $3)`, pointID, ownerID, ends); err != nil {
		return billing.PointBilling{}, fmt.Errorf("admin: trial insert: %w", err)
	}
	if _, err := tx.Exec(ctx, `UPDATE points SET trial_ends_at = $2 WHERE id = $1`, pointID, ends); err != nil {
		return billing.PointBilling{}, fmt.Errorf("admin: trial update: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return billing.PointBilling{}, fmt.Errorf("admin: trial commit: %w", err)
	}
	return s.billingPoint(ctx, ownerID, pointID)
}

// ClaimPayment — владелец нажал «Я оплатил». Точка не активируется: заявка
// ждёт подтверждения. Повторное нажатие возвращает уже существующую заявку,
// чтобы не плодить дубли.
func (s *Store) ClaimPayment(ctx context.Context, ownerID, pointID, comment string) (Payment, error) {
	comment = strings.TrimSpace(comment)
	if len([]rune(comment)) > 500 {
		comment = string([]rune(comment)[:500])
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Payment{}, fmt.Errorf("admin: claim tx: %w", err)
	}
	defer tx.Rollback(ctx)

	var code, verification string
	var paidUntil pgtype.Date
	var trialEnds pgtype.Timestamptz
	if err := tx.QueryRow(ctx, `
		SELECT payment_code, verification_status, paid_until, trial_ends_at
		FROM points
		WHERE id = $1 AND owner_id = $2 AND deleted_at IS NULL
		FOR UPDATE`, pointID, ownerID).Scan(&code, &verification, &paidUntil, &trialEnds); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return Payment{}, ErrPointNotFound
		}
		return Payment{}, fmt.Errorf("admin: claim point: %w", err)
	}
	if verification != "approved" {
		return Payment{}, ErrPointNotApproved
	}

	var existingID string
	err = tx.QueryRow(ctx, `
		SELECT id FROM payments
		WHERE point_id = $1 AND status = 'claimed'
		ORDER BY claimed_at DESC LIMIT 1`, pointID).Scan(&existingID)
	if err == nil {
		p, err := paymentByID(ctx, tx, existingID)
		if err != nil {
			return Payment{}, err
		}
		if err := tx.Commit(ctx); err != nil {
			return Payment{}, fmt.Errorf("admin: claim commit: %w", err)
		}
		return p, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return Payment{}, fmt.Errorf("admin: claim existing: %w", err)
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

	var id string
	if err := tx.QueryRow(ctx, `
		INSERT INTO payments (point_id, owner_id, amount_minor, period_start, period_end, code, comment)
		VALUES ($1, $2, $3, $4, $5, $6, $7)
		RETURNING id`,
		pointID, ownerID, billing.PriceMinor, start, end, code, comment).Scan(&id); err != nil {
		return Payment{}, fmt.Errorf("admin: claim insert: %w", err)
	}
	p, err := paymentByID(ctx, tx, id)
	if err != nil {
		return Payment{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return Payment{}, fmt.Errorf("admin: claim commit: %w", err)
	}
	return p, nil
}

func paymentByID(ctx context.Context, tx pgx.Tx, id string) (Payment, error) {
	var p Payment
	err := tx.QueryRow(ctx, `
		SELECT pm.id, pm.point_id, p.title, pm.amount_minor,
		       pm.period_start::text, pm.period_end::text, pm.status, pm.code,
		       pm.comment, pm.receipt_no, pm.review_note,
		       pm.claimed_at::text, COALESCE(pm.reviewed_at::text, '')
		FROM payments pm
		JOIN points p ON p.id = pm.point_id
		WHERE pm.id = $1`, id).Scan(&p.ID, &p.PointID, &p.PointTitle, &p.AmountMinor,
		&p.PeriodStart, &p.PeriodEnd, &p.Status, &p.Code,
		&p.Comment, &p.ReceiptNo, &p.ReviewNote,
		&p.ClaimedAt, &p.ReviewedAt)
	if err != nil {
		return Payment{}, fmt.Errorf("admin: payment load: %w", err)
	}
	return p, nil
}

/* ------------------------------- HTTP ----------------------------------- */

// Billing — GET /admin/billing: реквизиты, статусы точек и история.
func (h *Handlers) Billing(w http.ResponseWriter, r *http.Request) {
	session, ok := auth.FromContext(r.Context())
	if !ok {
		httpx.WriteError(w, httpx.ErrUnauthorized)
		return
	}
	points, err := h.store.BillingPoints(r.Context(), session.UserID)
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	payments, err := h.store.OwnerPayments(r.Context(), session.UserID)
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, BillingOverview{
		BillingDetails: h.details,
		Points:         points,
		Payments:       payments,
	})
}

// StartTrial — POST /admin/points/{id}/trial.
func (h *Handlers) StartTrial(w http.ResponseWriter, r *http.Request) {
	session, ok := auth.FromContext(r.Context())
	if !ok {
		httpx.WriteError(w, httpx.ErrUnauthorized)
		return
	}
	p, err := h.store.StartTrial(r.Context(), session.UserID, r.PathValue("id"))
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, p)
}

type claimPaymentRequest struct {
	Comment string `json:"comment"`
}

// ClaimPayment — POST /admin/points/{id}/claim-payment.
func (h *Handlers) ClaimPayment(w http.ResponseWriter, r *http.Request) {
	session, ok := auth.FromContext(r.Context())
	if !ok {
		httpx.WriteError(w, httpx.ErrUnauthorized)
		return
	}
	req := claimPaymentRequest{}
	if r.ContentLength != 0 {
		parsed, err := httpx.ReadJSON[claimPaymentRequest](r)
		if err != nil {
			httpx.WriteError(w, err)
			return
		}
		req = parsed
	}
	p, err := h.store.ClaimPayment(r.Context(), session.UserID, r.PathValue("id"), req.Comment)
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusCreated, p)
}
