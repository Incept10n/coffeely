package server

// E2E: полный SHA-256 акцепта и письмо-подтверждение после каждого акцепта,
// включая повторный (новая редакция) и отдельный акцепт политики ПД.

import (
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestLegalAcceptanceEmailE2E(t *testing.T) {
	e := newTestEnv(t)
	mail := &fakeMailer{}
	e.cfg.PublicSiteURL = "https://coffeely.test"
	app := NewAppWithMailer(e.pool, e.cfg, mail)
	e.app = app
	e.srv = httptest.NewServer(app.Handler)
	t.Cleanup(e.srv.Close)

	// Полный SHA-256 отдаётся в документе и совпадает с хешем content_md.
	status, privacy := e.doJSON(t, "GET", "/legal/documents/privacy", "", nil)
	if status != http.StatusOK {
		t.Fatalf("privacy: %d", status)
	}
	privacySHA, _ := privacy["sha256"].(string)
	if len(privacySHA) != 64 {
		t.Fatalf("privacy sha256: ждём 64 hex, получили %q", privacySHA)
	}
	sum := sha256.Sum256([]byte(privacy["content_md"].(string)))
	if hex.EncodeToString(sum[:]) != privacySHA {
		t.Fatal("privacy sha256 не совпадает с хешем content_md")
	}

	email := uniqueEmail()
	_, ownerReg := e.doJSON(t, "POST", "/owners/register", "", map[string]string{"email": email, "password": "supersecret1"})
	ownerAccess, _ := tokensFrom(t, ownerReg)

	// 1. Отдельный акцепт только политики → письмо только про политику.
	status, resp := e.doJSON(t, "POST", "/legal/acceptance", ownerAccess, map[string]any{
		"documents": []map[string]string{{"kind": "privacy", "version": privacy["version"].(string)}},
	})
	if status != http.StatusOK {
		t.Fatalf("accept privacy: %d %v", status, resp)
	}
	var outbox int
	if err := e.pool.QueryRow(t.Context(), `SELECT count(*) FROM legal_email_outbox`).Scan(&outbox); err != nil {
		t.Fatalf("outbox count: %v", err)
	}
	if outbox != 1 {
		t.Fatalf("outbox после акцепта политики: ждём 1, получили %d", outbox)
	}
	if n := app.LegalMail.Drain(t.Context()); n != 1 {
		t.Fatalf("Drain: ждём 1 письмо, обработали %d", n)
	}
	emails := mail.sentEmails()
	if len(emails) != 1 || emails[0].to != email {
		t.Fatalf("письмо после акцепта политики: %+v", emails)
	}
	body := emails[0].html
	if !strings.Contains(body, "Политика обработки персональных данных") ||
		!strings.Contains(body, privacySHA) || !strings.Contains(body, "https://coffeely.test/privacy") {
		t.Fatalf("письмо про политику неполное: %s", body)
	}
	if strings.Contains(body, "Публичная оферта для владельцев") {
		t.Fatal("в письме про политику лишний документ")
	}

	// 2. Повторный акцепт (оферта владельца) со сбоем почты → письмо в
	//    очереди с ретраем, затем доставляется.
	status, offer := e.doJSON(t, "GET", "/legal/documents/offer-owners", "", nil)
	if status != http.StatusOK {
		t.Fatalf("offer-owners: %d", status)
	}
	offerSHA, _ := offer["sha256"].(string)
	mail.mu.Lock()
	mail.fail = true
	mail.mu.Unlock()
	status, resp = e.doJSON(t, "POST", "/legal/acceptance", ownerAccess, map[string]any{
		"documents": []map[string]string{{"kind": "offer-owners", "version": offer["version"].(string)}},
	})
	if status != http.StatusOK {
		t.Fatalf("accept offer: %d %v", status, resp)
	}
	if n := app.LegalMail.Drain(t.Context()); n != 1 {
		t.Fatalf("Drain при сбое почты: ждём 1 попытку, получили %d", n)
	}
	var attempts int
	var sentAt, lastError *string
	if err := e.pool.QueryRow(t.Context(), `
		SELECT attempts, sent_at::text, last_error
		FROM legal_email_outbox ORDER BY id DESC LIMIT 1`).Scan(&attempts, &sentAt, &lastError); err != nil {
		t.Fatalf("outbox row: %v", err)
	}
	if attempts != 1 || sentAt != nil {
		t.Fatalf("после сбоя: attempts=%d sent_at=%v", attempts, sentAt)
	}
	if len(mail.sentEmails()) != 1 {
		t.Fatal("при сбое почты не должно быть новых доставленных писем")
	}
	// 2a. Число попыток не ограничено: после сотни ошибок задание остаётся
	//     pending, failed_at не ставится, backoff упирается в 1 час.
	if _, err := e.pool.Exec(t.Context(), `
		UPDATE legal_email_outbox SET attempts = 100, next_at = now() - interval '1 second'
		WHERE sent_at IS NULL AND failed_at IS NULL`); err != nil {
		t.Fatalf("подготовка attempts=100: %v", err)
	}
	if n := app.LegalMail.Drain(t.Context()); n != 1 {
		t.Fatalf("Drain на 101-й попытке: ждём 1, получили %d", n)
	}
	var manyAttempts int
	var manyNextAt time.Time
	var failedAt *string
	if err := e.pool.QueryRow(t.Context(), `
		SELECT attempts, next_at, failed_at::text
		FROM legal_email_outbox ORDER BY id DESC LIMIT 1`).Scan(&manyAttempts, &manyNextAt, &failedAt); err != nil {
		t.Fatalf("outbox row после 101-й попытки: %v", err)
	}
	if manyAttempts != 101 || failedAt != nil {
		t.Fatalf("после 101-й попытки: attempts=%d failed_at=%v", manyAttempts, failedAt)
	}
	if wait := time.Until(manyNextAt); wait < 55*time.Minute || wait > 61*time.Minute {
		t.Fatalf("после 101-й попытки next_at через %v, ждём ~1 час", wait)
	}
	// Почта ожила — возвращаем задание к отправке.
	mail.mu.Lock()
	mail.fail = false
	mail.mu.Unlock()
	if _, err := e.pool.Exec(t.Context(), `
		UPDATE legal_email_outbox SET next_at = now() - interval '1 second'
		WHERE sent_at IS NULL AND failed_at IS NULL`); err != nil {
		t.Fatalf("reset next_at: %v", err)
	}
	if n := app.LegalMail.Drain(t.Context()); n != 1 {
		t.Fatalf("Drain после восстановления почты: ждём 1, получили %d", n)
	}
	emails = mail.sentEmails()
	if len(emails) != 2 {
		t.Fatalf("ждём 2 письма, получили %d", len(emails))
	}
	if !strings.Contains(emails[1].html, "Публичная оферта для владельцев") ||
		!strings.Contains(emails[1].html, offerSHA) ||
		!strings.Contains(emails[1].html, "https://coffeely.test/offer-owners") {
		t.Fatalf("письмо про оферту неполное: %s", emails[1].html)
	}

	// 3. Повторный POST уже принятых редакций не плодит ни записей, ни писем.
	status, resp = e.doJSON(t, "POST", "/legal/acceptance", ownerAccess, map[string]any{})
	if status != http.StatusOK {
		t.Fatalf("повторный accept: %d %v", status, resp)
	}
	if err := e.pool.QueryRow(t.Context(), `SELECT count(*) FROM legal_email_outbox`).Scan(&outbox); err != nil {
		t.Fatalf("outbox count: %v", err)
	}
	if outbox != 2 {
		t.Fatalf("повторный POST не должен ставить письмо в очередь: outbox=%d", outbox)
	}
	if n := app.LegalMail.Drain(t.Context()); n != 0 {
		t.Fatalf("Drain после повтора: ждём 0, получили %d", n)
	}

	// 4. В БД — полный SHA-256, снимок email, IP и User-Agent.
	var dbSHA, dbEmail, dbIP, dbUA string
	if err := e.pool.QueryRow(t.Context(), `
		SELECT document_sha256, email, ip, user_agent
		FROM legal_acceptances
		WHERE document_kind = 'privacy' AND user_id = (SELECT id FROM users WHERE email::text = $1)
		ORDER BY accepted_at DESC LIMIT 1`, email).Scan(&dbSHA, &dbEmail, &dbIP, &dbUA); err != nil {
		t.Fatalf("legal_acceptances: %v", err)
	}
	if dbSHA != privacySHA || dbEmail != email {
		t.Fatalf("в БД: sha=%q email=%q", dbSHA, dbEmail)
	}
	if dbIP == "" || dbUA == "" {
		t.Fatalf("в БД нет ip/user_agent: ip=%q ua=%q", dbIP, dbUA)
	}
}
