package legal

import (
	"context"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// Политика хранения доказательств акцепта: пока аккаунт жив — записи не
// удаляются; после удаления аккаунта — ещё 3 года после его последнего
// акцепта (срок исковой давности, ст. 196 ГК РФ). Закрытые задания почтовой
// очереди храним 3 года с момента создания.
const (
	retentionYears    = 3
	retentionInterval = 24 * time.Hour
)

// PurgeExpired удаляет устаревшие записи по политике хранения и возвращает,
// сколько акцептов и заданий почты удалено. Вынесено отдельно от RunRetention,
// чтобы тесты проверяли правило с фиксированным now.
func PurgeExpired(ctx context.Context, pool *pgxpool.Pool, now time.Time) (acceptances, emails int64, err error) {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return 0, 0, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck // rollback после commit — no-op

	cutoff := now.AddDate(-retentionYears, 0, 0)

	// Удалённый аккаунт (user_id обнулился по ON DELETE SET NULL) — держим
	// все его акцепты до последнего + 3 года: строка удаляется, только если
	// у этого же account_ref нет ни одного акцепта не старше cutoff.
	tag, err := tx.Exec(ctx, `
		DELETE FROM legal_acceptances la
		WHERE la.user_id IS NULL
		  AND la.accepted_at < $1
		  AND NOT EXISTS (
		      SELECT 1 FROM legal_acceptances la2
		      WHERE la2.account_ref = la.account_ref AND la2.accepted_at >= $1
		  )`, cutoff)
	if err != nil {
		return 0, 0, err
	}
	acceptances = tag.RowsAffected()

	tag, err = tx.Exec(ctx, `
		DELETE FROM legal_email_outbox
		WHERE (sent_at IS NOT NULL OR failed_at IS NOT NULL) AND created_at < $1`, cutoff)
	if err != nil {
		return 0, 0, err
	}
	emails = tag.RowsAffected()

	if err := tx.Commit(ctx); err != nil {
		return 0, 0, err
	}
	return acceptances, emails, nil
}

// RunRetention — суточная фоновая очистка по политике хранения. Первый проход
// сразу при старте, дальше раз в 24 часа; на каждой реплике безопасно
// (DELETE идемпотентен).
func RunRetention(ctx context.Context, pool *pgxpool.Pool) {
	purge := func() {
		a, e, err := PurgeExpired(ctx, pool, time.Now())
		if err != nil {
			if ctx.Err() == nil {
				slog.Error("legal: retention purge", "err", err)
			}
			return
		}
		if a > 0 || e > 0 {
			slog.Info("legal: retention purge", "acceptances", a, "emails", e)
		}
	}
	purge()
	ticker := time.NewTicker(retentionInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			purge()
		}
	}
}
