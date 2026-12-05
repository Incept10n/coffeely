package legal

import (
	"context"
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

// Accept фиксирует акцепт редакции. Повторный акцепт не ошибка. IP и
// User-Agent сохраняем как доказательство: при смене текста или споре нужно
// показать не только «кто», но и «откуда и с какого клиента» пришло согласие.
// Первую запись не перезаписываем: она и есть юридически значимый момент.
func (s *Store) Accept(ctx context.Context, userID, kind, version, hash, ip, userAgent string) error {
	_, err := s.pool.Exec(ctx, `
		INSERT INTO legal_acceptances
		    (user_id, document_kind, document_version, document_hash, ip, user_agent)
		VALUES ($1, $2, $3, $4, $5, $6)
		ON CONFLICT (user_id, document_kind, document_version, document_hash)
		DO NOTHING`,
		userID, kind, version, hash, ip, userAgent,
	)
	if err != nil {
		return fmt.Errorf("legal: accept: %w", err)
	}
	return nil
}
