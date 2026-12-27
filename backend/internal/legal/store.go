package legal

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Store — факты акцепта документов пользователями.
type Store struct {
	pool *pgxpool.Pool
}

func NewStore(pool *pgxpool.Pool) *Store { return &Store{pool: pool} }

// AcceptedVersion — принятая редакция: версия и хеш текста.
type AcceptedVersion struct {
	Version  string
	Revision string
}

// Accepted — карта kind → последняя принятая редакция. Храним все версии,
// поэтому берём максимальную по времени акцепта.
func (s *Store) Accepted(ctx context.Context, userID string) (map[string]AcceptedVersion, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT DISTINCT ON (document_kind) document_kind, document_version, document_hash
		FROM legal_acceptances
		WHERE user_id = $1
		ORDER BY document_kind, accepted_at DESC`, userID)
	if err != nil {
		return nil, fmt.Errorf("legal: accepted: %w", err)
	}
	defer rows.Close()

	out := make(map[string]AcceptedVersion)
	for rows.Next() {
		var kind string
		var v AcceptedVersion
		if err := rows.Scan(&kind, &v.Version, &v.Revision); err != nil {
			return nil, fmt.Errorf("legal: scan accepted: %w", err)
		}
		out[kind] = v
	}
	return out, rows.Err()
}

// AcceptedAt — когда принята конкретная редакция (версия + хеш).
func (s *Store) AcceptedAt(ctx context.Context, userID, kind, version, hash string) (time.Time, bool, error) {
	var at time.Time
	err := s.pool.QueryRow(ctx, `
		SELECT accepted_at FROM legal_acceptances
		WHERE user_id = $1 AND document_kind = $2
		  AND document_version = $3 AND document_hash = $4`,
		userID, kind, version, hash,
	).Scan(&at)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return time.Time{}, false, nil
		}
		return time.Time{}, false, fmt.Errorf("legal: accepted at: %w", err)
	}
	return at, true, nil
}

// UserEmail — email пользователя для подтверждающего письма об акцепте.
func (s *Store) UserEmail(ctx context.Context, userID string) (string, error) {
	var email string
	if err := s.pool.QueryRow(ctx, `
		SELECT email::text FROM users WHERE id = $1`, userID).Scan(&email); err != nil {
		return "", fmt.Errorf("legal: user email: %w", err)
	}
	return email, nil
}

// AcceptInput — документ, который пользователь принимает в этом запросе.
type AcceptInput struct {
	Kind        string
	Title       string
	Version     string
	Revision    string
	SHA256      string
	PublishedAt string
}

// AcceptMany фиксирует акцепты в одной транзакции. Повторный акцепт той же
// редакции не ошибка и не создаёт новую запись. Если вставлена хотя бы одна
// новая запись и sendEmail, в ту же транзакцию кладётся письмо-подтверждение
// в legal_email_outbox: оно не потеряется, даже если почта/процесс упадут
// сразу после ответа. IP и User-Agent сохраняем как доказательство: при смене
// текста или споре нужно показать не только «кто», но и «откуда и с какого
// клиента» пришло согласие. Первую запись не перезаписываем: она и есть
// юридически значимый момент.
func (s *Store) AcceptMany(ctx context.Context, userID, email, ip, userAgent string, items []AcceptInput, sendEmail bool) (int, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return 0, fmt.Errorf("legal: accept tx: %w", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck // rollback после commit — no-op

	accepted := make([]acceptanceEmailDoc, 0, len(items))
	var acceptedAt time.Time
	for _, it := range items {
		var at time.Time
		err := tx.QueryRow(ctx, `
			INSERT INTO legal_acceptances
			    (user_id, account_ref, email, document_kind, document_version, document_hash,
			     document_sha256, ip, user_agent)
			VALUES ($1, $1, $2, $3, $4, $5, $6, $7, $8)
			ON CONFLICT (user_id, document_kind, document_version, document_hash)
			DO NOTHING
			RETURNING accepted_at`,
			userID, email, it.Kind, it.Version, it.Revision, it.SHA256, ip, userAgent,
		).Scan(&at)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				continue // эта редакция уже принята — не дублируем
			}
			return 0, fmt.Errorf("legal: accept: %w", err)
		}
		acceptedAt = at
		accepted = append(accepted, acceptanceEmailDoc{
			Kind:        it.Kind,
			Title:       it.Title,
			Version:     it.Version,
			PublishedAt: it.PublishedAt,
			SHA256:      it.SHA256,
		})
	}
	if len(accepted) == 0 {
		return 0, tx.Commit(ctx)
	}

	if sendEmail && email != "" {
		payload, err := json.Marshal(acceptanceEmailPayload{
			AcceptedAt: acceptedAt.UTC().Format(time.RFC3339),
			IP:         ip,
			UserAgent:  userAgent,
			Documents:  accepted,
		})
		if err != nil {
			return 0, fmt.Errorf("legal: email payload: %w", err)
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO legal_email_outbox (to_email, payload) VALUES ($1, $2)`,
			email, payload); err != nil {
			return 0, fmt.Errorf("legal: email enqueue: %w", err)
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return 0, fmt.Errorf("legal: accept commit: %w", err)
	}
	return len(accepted), nil
}
