package server

// E2E: политика хранения доказательств акцепта — пока аккаунт жив, записи не
// удаляются; после удаления аккаунта — ещё 3 года после его последнего акцепта.

import (
	"testing"
	"time"

	"github.com/Incept10n/coffeely/backend/internal/legal"
)

func TestLegalRetentionE2E(t *testing.T) {
	e := newTestEnv(t)
	ctx := t.Context()
	now := time.Now().UTC()

	var liveID string
	if err := e.pool.QueryRow(ctx, `
		INSERT INTO users (role, email, password_hash) VALUES ('client', $1, 'x') RETURNING id`,
		uniqueEmail()).Scan(&liveID); err != nil {
		t.Fatalf("live user: %v", err)
	}

	insertAcceptance := func(userID *string, accountRef string, at time.Time) {
		t.Helper()
		if _, err := e.pool.Exec(ctx, `
			INSERT INTO legal_acceptances
			    (user_id, account_ref, email, document_kind, document_version, document_hash,
			     document_sha256, ip, user_agent, accepted_at)
			VALUES ($1, $2, 'old@test.coffeely', 'privacy', '1.0', md5(random()::text),
			        repeat('a', 64), '203.0.113.1', 'test', $3)`,
			userID, accountRef, at); err != nil {
			t.Fatalf("insert acceptance: %v", err)
		}
	}

	// Живой аккаунт: даже акцепт 10-летней давности не удаляется.
	insertAcceptance(&liveID, liveID, now.AddDate(-10, 0, 0))

	// Удалённый аккаунт №1: последний акцепт год назад → обе записи (и
	// пятилетняя) остаются: 3 года после последнего ещё не прошли.
	keepRef := "11111111-1111-1111-1111-111111111111"
	insertAcceptance(nil, keepRef, now.AddDate(-5, 0, 0))
	insertAcceptance(nil, keepRef, now.AddDate(-1, 0, 0))

	// Удалённый аккаунт №2: последний акцепт 4 года назад → удаляются обе.
	dropRef := "22222222-2222-2222-2222-222222222222"
	insertAcceptance(nil, dropRef, now.AddDate(-5, 0, 0))
	insertAcceptance(nil, dropRef, now.AddDate(-4, 0, 0))

	// Почта: закрытые задания старше 3 лет удаляются, свежие и pending — нет.
	insertOutbox := func(created time.Time, sent bool, failed bool) {
		t.Helper()
		var sentAt, failedAt any
		if sent {
			sentAt = created
		}
		if failed {
			failedAt = created
		}
		if _, err := e.pool.Exec(ctx, `
			INSERT INTO legal_email_outbox (to_email, payload, created_at, sent_at, failed_at)
			VALUES ('old@test.coffeely', '{}'::jsonb, $1, $2, $3)`, created, sentAt, failedAt); err != nil {
			t.Fatalf("insert outbox: %v", err)
		}
	}
	insertOutbox(now.AddDate(-4, 0, 0), true, false)  // удалить
	insertOutbox(now.AddDate(-2, 0, 0), false, true)  // оставить (свежее)
	insertOutbox(now.AddDate(-5, 0, 0), false, false) // оставить (ещё не отправлено)

	deletedAcc, deletedMail, err := legal.PurgeExpired(ctx, e.pool, now)
	if err != nil {
		t.Fatalf("PurgeExpired: %v", err)
	}
	if deletedAcc != 2 || deletedMail != 1 {
		t.Fatalf("удалено: acceptances=%d emails=%d, ждём 2 и 1", deletedAcc, deletedMail)
	}

	var accCount, keepCount, liveCount, outboxCount int
	if err := e.pool.QueryRow(ctx, `SELECT count(*) FROM legal_acceptances`).Scan(&accCount); err != nil {
		t.Fatal(err)
	}
	if err := e.pool.QueryRow(ctx, `SELECT count(*) FROM legal_acceptances WHERE account_ref = $1`, keepRef).Scan(&keepCount); err != nil {
		t.Fatal(err)
	}
	if err := e.pool.QueryRow(ctx, `SELECT count(*) FROM legal_acceptances WHERE user_id = $1`, liveID).Scan(&liveCount); err != nil {
		t.Fatal(err)
	}
	if err := e.pool.QueryRow(ctx, `SELECT count(*) FROM legal_email_outbox`).Scan(&outboxCount); err != nil {
		t.Fatal(err)
	}
	if accCount != 3 || keepCount != 2 || liveCount != 1 {
		t.Fatalf("после очистки: всего=%d keep=%d live=%d", accCount, keepCount, liveCount)
	}
	if outboxCount != 2 {
		t.Fatalf("outbox после очистки: ждём 2, получили %d", outboxCount)
	}

	// Повторный запуск ничего не ломает.
	againAcc, againMail, err := legal.PurgeExpired(ctx, e.pool, now)
	if err != nil || againAcc != 0 || againMail != 0 {
		t.Fatalf("повторная очистка: acc=%d mail=%d err=%v", againAcc, againMail, err)
	}
}
