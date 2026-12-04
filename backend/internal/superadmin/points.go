package superadmin

// Модерация точек: заявки на добавление кофейни. Владелец создаёт точку с
// адресом и пином на карте, она получает статус pending и не видна гостям.
// Мы открываем заявку в /admin, сверяем адрес с картой и подтверждаем или
// отклоняем. Только approved-точки попадают в приложение.

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/Incept10n/coffeely/backend/internal/httpx"
)

var (
	ErrPointNotFound      = httpx.NewError(404, "point_not_found", "точка не найдена")
	ErrBadDecision        = httpx.NewError(400, "bad_decision", "решение должно быть approve или reject")
	ErrRejectNoteRequired = httpx.NewError(400, "note_required", "укажите причину отказа")
)

// ModerationPoint — заявка на точку для внутренней админки.
type ModerationPoint struct {
	ID                 string   `json:"id"`
	Title              string   `json:"title"`
	Address            string   `json:"address"`
	Lat                *float64 `json:"lat,omitempty"`
	Lng                *float64 `json:"lng,omitempty"`
	VerificationStatus string   `json:"verification_status"`
	VerificationNote   string   `json:"verification_note"`
	RequestedAt        string   `json:"requested_at"`
	CreatedAt          string   `json:"created_at"`
	OwnerEmail         string   `json:"owner_email"`
	BrandName          string   `json:"brand_name"`
}

const moderationPointColumns = `
	p.id, p.title, COALESCE(p.address, ''), p.lat, p.lng,
	p.verification_status, p.verification_note,
	p.verification_requested_at::text, p.created_at::text,
	COALESCE(u.email::text, ''), COALESCE(u.brand_name, '')`

func scanModerationPoint(row pgx.Row) (ModerationPoint, error) {
	var p ModerationPoint
	err := row.Scan(&p.ID, &p.Title, &p.Address, &p.Lat, &p.Lng,
		&p.VerificationStatus, &p.VerificationNote,
		&p.RequestedAt, &p.CreatedAt, &p.OwnerEmail, &p.BrandName)
	return p, err
}

// PendingPoints — очередь заявок в порядке подачи.
func (s *Store) PendingPoints(ctx context.Context) ([]ModerationPoint, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT `+moderationPointColumns+`
		FROM points p
		LEFT JOIN users u ON u.id = p.owner_id
		WHERE p.verification_status = 'pending' AND p.deleted_at IS NULL
		ORDER BY p.verification_requested_at, p.created_at`)
	if err != nil {
		return nil, fmt.Errorf("superadmin: pending points: %w", err)
	}
	defer rows.Close()

	out := []ModerationPoint{}
	for rows.Next() {
		p, err := scanModerationPoint(rows)
		if err != nil {
			return nil, fmt.Errorf("superadmin: pending points scan: %w", err)
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// ReviewPoint — подтвердить или отклонить заявку. Для отказа нужна причина:
// владелец должен понимать, что исправить. Повторная проверка уже принятой
// точки разрешена (например, после жалобы гостя).
func (s *Store) ReviewPoint(ctx context.Context, pointID, decision, note string) (ModerationPoint, error) {
	status := ""
	switch decision {
	case "approve":
		status = "approved"
	case "reject":
		status = "rejected"
	default:
		return ModerationPoint{}, ErrBadDecision
	}
	note = strings.TrimSpace(note)
	if status == "rejected" && note == "" {
		return ModerationPoint{}, ErrRejectNoteRequired
	}

	var id string
	err := s.pool.QueryRow(ctx, `
		UPDATE points
		SET verification_status = $2, verification_note = $3, verification_reviewed_at = now()
		WHERE id = $1 AND deleted_at IS NULL
		RETURNING id`, pointID, status, note).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return ModerationPoint{}, ErrPointNotFound
	}
	if err != nil {
		return ModerationPoint{}, fmt.Errorf("superadmin: review point: %w", err)
	}

	p, err := scanModerationPoint(s.pool.QueryRow(ctx, `
		SELECT `+moderationPointColumns+`
		FROM points p
		LEFT JOIN users u ON u.id = p.owner_id
		WHERE p.id = $1`, pointID))
	if err != nil {
		return ModerationPoint{}, fmt.Errorf("superadmin: review point reload: %w", err)
	}
	return p, nil
}
