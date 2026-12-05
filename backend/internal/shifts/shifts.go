// Package shifts — график работы бариста: какие дни, точки и часы смены.
//
// Один бариста может работать на нескольких точках. Точки задаются графиком
// смен; обязательной привязки к точке нет. barista_points остаётся только у
// старых аккаунтов (и как необязательный запасной вариант, если на сегодня
// смен нет). Как только у владельца появляются смены, его точки считаются
// управляемыми графиком: гости видят их открытыми только в часы, когда на
// точке есть бариста.
package shifts

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Incept10n/coffeely/backend/internal/httpx"
)

var (
	ErrBaristaNotFound = httpx.NewError(404, "barista_not_found", "бариста не найден")
	ErrShiftNotFound   = httpx.NewError(404, "shift_not_found", "смена не найдена")
	ErrForeignPoint    = httpx.NewError(403, "point_foreign", "точка принадлежит другому владельцу")
	ErrBadShift        = httpx.NewError(400, "bad_shift", "некорректная смена: проверьте дату и время")
	ErrShiftOverlap    = httpx.NewError(409, "shift_overlap", "у бариста уже есть смена в это время")
)

var (
	dateRe = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}$`)
	hmRe   = regexp.MustCompile(`^([01]?\d|2[0-3]):[0-5]\d$`)
)

// Shift — одна смена баристы на точке. WorkDate и время — локальные для точки.
type Shift struct {
	ID         string `json:"id"`
	BaristaID  string `json:"barista_id,omitempty"`
	PointID    string `json:"point_id"`
	PointTitle string `json:"point_title"`
	WorkDate   string `json:"work_date"` // YYYY-MM-DD
	StartsAt   string `json:"starts_at"` // HH:MM
	EndsAt     string `json:"ends_at"`   // HH:MM (24:00 допустимо)
}

// PointRef — точка, доступная баристе сегодня, и часы его смены на ней.
type PointRef struct {
	ID         string `json:"id"`
	Title      string `json:"title"`
	Address    string `json:"address,omitempty"`
	ShiftStart string `json:"shift_start,omitempty"`
	ShiftEnd   string `json:"shift_end,omitempty"`
	// Живой перерыв на точке (включает бариста из приложения).
	OnBreak          bool   `json:"on_break"`
	BreakEndsAt      string `json:"break_ends_at,omitempty"`
	BreakSecondsLeft int64  `json:"break_seconds_left"`
}

// Store — SQL графика смен.
type Store struct {
	pool *pgxpool.Pool
}

func NewStore(pool *pgxpool.Pool) *Store { return &Store{pool: pool} }

// Create создаёт смену. Владелец может ставить смены только своим бариста и
// своим точкам. Время — локальное для точки, смена в пределах календарного дня.
func (s *Store) Create(ctx context.Context, ownerID, baristaID, pointID, workDate, startsAt, endsAt string) (Shift, error) {
	workDate, startsAt, endsAt, err := validateShift(workDate, startsAt, endsAt)
	if err != nil {
		return Shift{}, err
	}

	owned, err := s.baristaOwnedBy(ctx, ownerID, baristaID)
	if err != nil {
		return Shift{}, err
	}
	if !owned {
		return Shift{}, ErrBaristaNotFound
	}

	var pointTitle string
	err = s.pool.QueryRow(ctx, `
		SELECT title FROM points
		WHERE id = $1 AND owner_id = $2 AND deleted_at IS NULL`, pointID, ownerID,
	).Scan(&pointTitle)
	if err == pgx.ErrNoRows {
		return Shift{}, ErrForeignPoint
	}
	if err != nil {
		return Shift{}, fmt.Errorf("shifts: point check: %w", err)
	}

	// Один бариста не может стоять на двух точках одновременно.
	var overlap bool
	if err := s.pool.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM barista_shifts s
			JOIN points p ON p.id = s.point_id
			WHERE s.barista_id = $1 AND s.work_date = $2::date
			  AND p.deleted_at IS NULL
			  AND s.starts_at < $4::time AND s.ends_at > $3::time
		)`, baristaID, workDate, startsAt, endsAt,
	).Scan(&overlap); err != nil {
		return Shift{}, fmt.Errorf("shifts: overlap check: %w", err)
	}
	if overlap {
		return Shift{}, ErrShiftOverlap
	}

	var sh Shift
	err = s.pool.QueryRow(ctx, `
		INSERT INTO barista_shifts (barista_id, point_id, work_date, starts_at, ends_at)
		VALUES ($1, $2, $3::date, $4::time, $5::time)
		RETURNING id`,
		baristaID, pointID, workDate, startsAt, endsAt,
	).Scan(&sh.ID)
	if err != nil {
		return Shift{}, fmt.Errorf("shifts: insert: %w", err)
	}

	sh.BaristaID, sh.PointID, sh.PointTitle = baristaID, pointID, pointTitle
	sh.WorkDate, sh.StartsAt, sh.EndsAt = workDate, normalizeHM(startsAt), normalizeHM(endsAt)
	return sh, nil
}

// ListForOwner — смены баристы за диапазон дат; владелец видит только своих.
func (s *Store) ListForOwner(ctx context.Context, ownerID, baristaID, from, to string) ([]Shift, error) {
	owned, err := s.baristaOwnedBy(ctx, ownerID, baristaID)
	if err != nil {
		return nil, err
	}
	if !owned {
		return nil, ErrBaristaNotFound
	}
	return s.list(ctx, baristaID, from, to)
}

// ListForBarista — собственный график баристы за диапазон дат.
func (s *Store) ListForBarista(ctx context.Context, baristaID, from, to string) ([]Shift, error) {
	return s.list(ctx, baristaID, from, to)
}

func (s *Store) list(ctx context.Context, baristaID, from, to string) ([]Shift, error) {
	from, to, err := validateRange(from, to)
	if err != nil {
		return nil, err
	}
	rows, err := s.pool.Query(ctx, `
		SELECT s.id, s.barista_id, s.point_id, p.title,
		       to_char(s.work_date, 'YYYY-MM-DD'),
		       to_char(s.starts_at, 'HH24:MI'),
		       to_char(s.ends_at, 'HH24:MI')
		FROM barista_shifts s
		JOIN points p ON p.id = s.point_id
		WHERE s.barista_id = $1
		  AND s.work_date BETWEEN $2::date AND $3::date
		  AND p.deleted_at IS NULL
		ORDER BY s.work_date, s.starts_at, p.title`,
		baristaID, from, to,
	)
	if err != nil {
		return nil, fmt.Errorf("shifts: list: %w", err)
	}
	defer rows.Close()

	out := []Shift{}
	for rows.Next() {
		var sh Shift
		if err := rows.Scan(&sh.ID, &sh.BaristaID, &sh.PointID, &sh.PointTitle,
			&sh.WorkDate, &sh.StartsAt, &sh.EndsAt); err != nil {
			return nil, fmt.Errorf("shifts: scan: %w", err)
		}
		out = append(out, sh)
	}
	return out, rows.Err()
}

// Delete удаляет смену; владелец — только смену на своей точке.
func (s *Store) Delete(ctx context.Context, ownerID, shiftID string) error {
	tag, err := s.pool.Exec(ctx, `
		DELETE FROM barista_shifts s
		USING points p
		WHERE s.point_id = p.id AND s.id = $1 AND p.owner_id = $2`,
		shiftID, ownerID,
	)
	if err != nil {
		return fmt.Errorf("shifts: delete: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrShiftNotFound
	}
	return nil
}

// AccessiblePoints — точки, где бариста может работать сегодня. Если на
// сегодня смен нет, возвращается старая привязка barista_points (совместимость
// с аккаунтами, созданными до графика); у новых бариста её нет.
func (s *Store) AccessiblePoints(ctx context.Context, baristaID string, now time.Time) ([]PointRef, error) {
	rows, err := s.pool.Query(ctx, `
		WITH today AS (
			SELECT p.id, p.title, COALESCE(p.address, '') AS address,
			       to_char(min(s.starts_at), 'HH24:MI') AS shift_start,
			       to_char(max(s.ends_at), 'HH24:MI') AS shift_end
			FROM barista_shifts s
			JOIN points p ON p.id = s.point_id
			WHERE s.barista_id = $1
			  AND s.work_date = ($2::timestamptz AT TIME ZONE p.timezone)::date
			  AND p.deleted_at IS NULL
			GROUP BY p.id, p.title, p.address
		)
		SELECT id, title, address, shift_start, shift_end FROM today
		UNION ALL
		SELECT p.id, p.title, COALESCE(p.address, ''), '', ''
		FROM barista_points bp
		JOIN points p ON p.id = bp.point_id
		WHERE bp.user_id = $1
		  AND p.deleted_at IS NULL
		  AND NOT EXISTS (SELECT 1 FROM today)
		ORDER BY shift_start NULLS LAST, title`,
		baristaID, now,
	)
	if err != nil {
		return nil, fmt.Errorf("shifts: accessible points: %w", err)
	}
	defer rows.Close()

	out := []PointRef{}
	for rows.Next() {
		var p PointRef
		if err := rows.Scan(&p.ID, &p.Title, &p.Address, &p.ShiftStart, &p.ShiftEnd); err != nil {
			return nil, fmt.Errorf("shifts: scan point: %w", err)
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// CanWorkAt — может ли бариста менять заказы на этой точке сегодня. Днём
// смены доступны все точки из графика на сегодня; если смен на сегодня нет —
// работает старая привязка barista_points (если она есть).
func (s *Store) CanWorkAt(ctx context.Context, baristaID, pointID string, now time.Time) (bool, error) {
	var ok bool
	err := s.pool.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1
			FROM barista_shifts s
			JOIN points p ON p.id = s.point_id
			WHERE s.barista_id = $1 AND s.point_id = $2
			  AND s.work_date = ($3::timestamptz AT TIME ZONE p.timezone)::date
		) OR (
			NOT EXISTS (
				SELECT 1
				FROM barista_shifts s2
				JOIN points p2 ON p2.id = s2.point_id
				WHERE s2.barista_id = $1
				  AND s2.work_date = ($3::timestamptz AT TIME ZONE p2.timezone)::date
			)
			AND EXISTS (
				SELECT 1 FROM barista_points bp
				WHERE bp.user_id = $1 AND bp.point_id = $2
			)
		)`,
		baristaID, pointID, now,
	).Scan(&ok)
	if err != nil {
		return false, fmt.Errorf("shifts: can work: %w", err)
	}
	return ok, nil
}

func (s *Store) baristaOwnedBy(ctx context.Context, ownerID, baristaID string) (bool, error) {
	var ok bool
	err := s.pool.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM users u
			WHERE u.id = $1 AND u.role = 'barista'
			  AND (
			    u.owner_id = $2
			    OR EXISTS (
			      SELECT 1 FROM barista_points bp
			      JOIN points p ON p.id = bp.point_id
			      WHERE bp.user_id = u.id AND p.owner_id = $2 AND p.deleted_at IS NULL
			    )
			    OR EXISTS (
			      SELECT 1 FROM barista_shifts s
			      JOIN points p ON p.id = s.point_id
			      WHERE s.barista_id = u.id AND p.owner_id = $2 AND p.deleted_at IS NULL
			    )
			  )
		)`, baristaID, ownerID,
	).Scan(&ok)
	if err != nil {
		return false, fmt.Errorf("shifts: barista owner: %w", err)
	}
	return ok, nil
}

func validateShift(workDate, startsAt, endsAt string) (string, string, string, error) {
	workDate = strings.TrimSpace(workDate)
	startsAt = strings.TrimSpace(startsAt)
	endsAt = strings.TrimSpace(endsAt)
	if !dateRe.MatchString(workDate) {
		return "", "", "", ErrBadShift
	}
	if _, err := time.Parse("2006-01-02", workDate); err != nil {
		return "", "", "", ErrBadShift
	}
	if !hmRe.MatchString(startsAt) {
		return "", "", "", ErrBadShift
	}
	// 24:00 — конец смены в полночь; PostgreSQL time это принимает.
	if endsAt != "24:00" && !hmRe.MatchString(endsAt) {
		return "", "", "", ErrBadShift
	}
	if hmToMinutes(endsAt) <= hmToMinutes(startsAt) {
		return "", "", "", ErrBadShift
	}
	return workDate, normalizeHM(startsAt), normalizeHM(endsAt), nil
}

func validateRange(from, to string) (string, string, error) {
	from, to = strings.TrimSpace(from), strings.TrimSpace(to)
	if from == "" || to == "" {
		now := time.Now()
		from = time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, now.Location()).Format("2006-01-02")
		to = time.Date(now.Year(), now.Month()+1, 0, 0, 0, 0, 0, now.Location()).Format("2006-01-02")
	}
	if !dateRe.MatchString(from) || !dateRe.MatchString(to) {
		return "", "", ErrBadShift
	}
	fromT, err1 := time.Parse("2006-01-02", from)
	toT, err2 := time.Parse("2006-01-02", to)
	if err1 != nil || err2 != nil || toT.Before(fromT) {
		return "", "", ErrBadShift
	}
	return from, to, nil
}

func normalizeHM(hm string) string {
	parts := strings.SplitN(hm, ":", 2)
	if len(parts) != 2 {
		return hm
	}
	var h, m int
	_, _ = fmt.Sscanf(parts[0], "%d", &h)
	_, _ = fmt.Sscanf(parts[1], "%d", &m)
	return fmt.Sprintf("%02d:%02d", h, m)
}

func hmToMinutes(hm string) int {
	parts := strings.SplitN(hm, ":", 2)
	if len(parts) != 2 {
		return 0
	}
	var h, m int
	_, _ = fmt.Sscanf(parts[0], "%d", &h)
	_, _ = fmt.Sscanf(parts[1], "%d", &m)
	return h*60 + m
}
