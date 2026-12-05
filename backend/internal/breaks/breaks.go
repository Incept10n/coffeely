// Package breaks — временные перерывы бариста на точке.
//
// Статические перерывы точки (обед по расписанию) живут в capacity_config.
// Здесь — живой перерыв: бариста нажал «Перерыв», выбрал, на сколько минут
// уходит, и точка для гостей закрывается до этого времени. Активный перерыв
// один на точку: точка — один производственный поток (AIK-11), два бариста
// на одной точке одновременно не готовят.
package breaks

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Incept10n/coffeely/backend/internal/httpx"
)

// MaxMinutes — верхняя граница перерыва. Перерыв длиннее четырёх часов —
// это уже закрытие точки, его оформляет владелец через is_active/график.
const MaxMinutes = 240

var ErrBadDuration = httpx.NewError(400, "bad_break_duration",
	"укажите длительность перерыва от 1 до 240 минут")

// State — состояние перерыва для приложения баристы и гостя.
type State struct {
	Active      bool   `json:"active"`
	EndsAt      string `json:"ends_at,omitempty"`
	SecondsLeft int64  `json:"seconds_left"`
}

// StateAt собирает State по времени окончания активного перерыва.
func StateAt(endsAt *time.Time, now time.Time) State {
	if endsAt == nil || !endsAt.After(now) {
		return State{}
	}
	return State{
		Active:      true,
		EndsAt:      endsAt.UTC().Format(time.RFC3339),
		SecondsLeft: int64(endsAt.Sub(now) / time.Second),
	}
}

// Store — SQL временных перерывов.
type Store struct {
	pool *pgxpool.Pool
}

func NewStore(pool *pgxpool.Pool) *Store { return &Store{pool: pool} }

// Active — когда закончится активный перерыв точки, или nil.
func (s *Store) Active(ctx context.Context, pointID string, now time.Time) (*time.Time, error) {
	return ActiveTx(ctx, s.pool, pointID, now)
}

// ActiveTx — активный перерыв в переданном соединении/транзакции.
func ActiveTx(ctx context.Context, q pgxQuerier, pointID string, now time.Time) (*time.Time, error) {
	var endsAt time.Time
	err := q.QueryRow(ctx, `
		SELECT ends_at FROM point_breaks
		WHERE point_id = $1 AND starts_at <= $2 AND ends_at > $2
		ORDER BY starts_at DESC
		LIMIT 1`, pointID, now).Scan(&endsAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("breaks: active: %w", err)
	}
	return &endsAt, nil
}

type pgxQuerier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// Start включает перерыв на minutes минут. Если перерыв уже идёт, его конец
// переносится: бариста может продлить или сократить паузу, не плодя записи.
func (s *Store) Start(ctx context.Context, pointID, baristaID string, minutes int, now time.Time) (State, error) {
	if minutes < 1 || minutes > MaxMinutes {
		return State{}, ErrBadDuration
	}
	endsAt := now.Add(time.Duration(minutes) * time.Minute)

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return State{}, fmt.Errorf("breaks: start tx: %w", err)
	}
	defer tx.Rollback(ctx)

	// Один активный перерыв на точку: два одновременных нажатия не должны
	// создать две записи, иначе точка закроется дважды на разные сроки.
	if _, err := tx.Exec(ctx,
		`SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, pointID+"|break",
	); err != nil {
		return State{}, fmt.Errorf("breaks: lock: %w", err)
	}

	var id string
	err = tx.QueryRow(ctx, `
		SELECT id FROM point_breaks
		WHERE point_id = $1 AND starts_at <= $2 AND ends_at > $2
		ORDER BY starts_at DESC
		LIMIT 1
		FOR UPDATE`, pointID, now).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		err = tx.QueryRow(ctx, `
			INSERT INTO point_breaks (point_id, barista_id, starts_at, ends_at)
			VALUES ($1, NULLIF($2, '')::uuid, $3, $4)
			RETURNING id`, pointID, baristaID, now, endsAt).Scan(&id)
	} else if err == nil {
		_, err = tx.Exec(ctx, `UPDATE point_breaks SET ends_at = $2 WHERE id = $1`, id, endsAt)
	}
	if err != nil {
		return State{}, fmt.Errorf("breaks: start: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return State{}, fmt.Errorf("breaks: start commit: %w", err)
	}
	return StateAt(&endsAt, now), nil
}

// End завершает активный перерыв сейчас. Если перерыва нет — возвращает
// неактивное состояние: повторное нажатие «Выйти с перерыва» не ошибка.
func (s *Store) End(ctx context.Context, pointID string, now time.Time) (State, error) {
	tag, err := s.pool.Exec(ctx, `
		UPDATE point_breaks SET ends_at = $2
		WHERE point_id = $1 AND starts_at <= $2 AND ends_at > $2`, pointID, now)
	if err != nil {
		return State{}, fmt.Errorf("breaks: end: %w", err)
	}
	_ = tag
	return State{}, nil
}
