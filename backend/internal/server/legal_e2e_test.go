package server

// E2E: юридические документы и акцепт версий.

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Incept10n/coffeely/backend/internal/auth"
)

func TestLegalDocumentsE2E(t *testing.T) {
	e := newTestEnv(t)
	e.srv = httptest.NewServer(e.handler)
	t.Cleanup(e.srv.Close)

	// Публичный список и полный текст.
	status, resp := e.doJSON(t, "GET", "/legal/documents", "", nil)
	if status != http.StatusOK {
		t.Fatalf("documents: %d", status)
	}
	docs := resp["documents"].([]any)
	if len(docs) != 2 {
		t.Fatalf("публично ожидали 2 документа, получили %d", len(docs))
	}
	status, doc := e.doJSON(t, "GET", "/legal/documents/offer-guests", "", nil)
	if status != http.StatusOK || doc["version"] != "1.4" {
		t.Fatalf("offer-guests: %d %v", status, doc)
	}
	if doc["content_md"] == "" {
		t.Fatal("offer-guests: пустой текст")
	}
	// Оферта для владельцев больше не публикуется: только владельцу после входа.
	if status, _ := e.doJSON(t, "GET", "/legal/documents/offer-owners", "", nil); status != http.StatusUnauthorized {
		t.Fatalf("offer-owners без токена: ждём 401, получили %d", status)
	}
	if status, _ := e.doJSON(t, "GET", "/legal/documents/unknown", "", nil); status != http.StatusNotFound {
		t.Fatalf("неизвестный документ: ждём 404, получили %d", status)
	}

	// Новый клиент видит два документа к акцепту.
	_, reg := e.doJSON(t, "POST", "/auth/register", "", map[string]string{"email": uniqueEmail(), "password": "supersecret1"})
	clientAccess, _ := tokensFrom(t, reg)
	status, resp = e.doJSON(t, "GET", "/legal/acceptance", clientAccess, nil)
	if status != http.StatusOK {
		t.Fatalf("acceptance: %d", status)
	}
	if pending := len(resp["pending"].([]any)); pending != 2 {
		t.Fatalf("клиент: ожидали 2 новых документа, получили %d", pending)
	}

	// Акцепт без списка принимает все текущие документы роли.
	status, resp = e.doJSON(t, "POST", "/legal/acceptance", clientAccess, map[string]any{})
	if status != http.StatusOK {
		t.Fatalf("accept: %d %v", status, resp)
	}
	if pending := len(resp["pending"].([]any)); pending != 0 {
		t.Fatalf("после акцепта остались документы: %d", pending)
	}

	// Владелец видит свою оферту (1.3) и политику; оферта гостей ему не положена.
	ownerResp := ownerSession(t, e, "")
	ownerAccess, _ := tokensFrom(t, ownerResp)
	status, doc = e.doJSON(t, "GET", "/legal/documents/offer-owners", ownerAccess, nil)
	if status != http.StatusOK || doc["version"] != "1.3" {
		t.Fatalf("offer-owners владельцу: %d %v", status, doc)
	}
	if doc["content_md"] == "" {
		t.Fatal("offer-owners: пустой текст")
	}
	if status, _ := e.doJSON(t, "GET", "/legal/documents/offer-owners", clientAccess, nil); status != http.StatusForbidden {
		t.Fatalf("offer-owners клиенту: ждём 403, получили %d", status)
	}
	status, resp = e.doJSON(t, "GET", "/legal/acceptance", ownerAccess, nil)
	if status != http.StatusOK || len(resp["pending"].([]any)) != 2 {
		t.Fatalf("владелец: %d %v", status, resp)
	}
	status, _ = e.doJSON(t, "POST", "/legal/acceptance", ownerAccess, map[string]any{
		"documents": []map[string]string{{"kind": "offer-guests", "version": "1.4"}},
	})
	if status != http.StatusBadRequest {
		t.Fatalf("владелец принимает чужой документ: ждём 400, получили %d", status)
	}

	// Устаревшая версия — конфликт, а не тихий акцепт.
	status, _ = e.doJSON(t, "POST", "/legal/acceptance", ownerAccess, map[string]any{
		"documents": []map[string]string{{"kind": "offer-owners", "version": "0.9"}},
	})
	if status != http.StatusConflict {
		t.Fatalf("старая версия: ждём 409, получили %d", status)
	}
}

func TestSessionExpiredE2E(t *testing.T) {
	e := newTestEnv(t)
	e.srv = httptest.NewServer(e.handler)
	t.Cleanup(e.srv.Close)

	_, reg := e.doJSON(t, "POST", "/auth/register", "", map[string]string{"email": uniqueEmail(), "password": "supersecret1"})
	_, refresh := tokensFrom(t, reg)

	// Состариваем refresh на 31 день: сессия за месячный простой истекла.
	if _, err := e.pool.Exec(t.Context(),
		`UPDATE refresh_tokens SET expires_at = now() - interval '1 day' WHERE token_hash = $1`,
		auth.HashRefreshToken(refresh),
	); err != nil {
		t.Fatalf("состарить refresh: %v", err)
	}

	status, resp := e.doJSON(t, "POST", "/auth/refresh", "", map[string]string{"refresh_token": refresh})
	if status != http.StatusUnauthorized {
		t.Fatalf("refresh: ждём 401, получили %d: %v", status, resp)
	}
	if resp["code"] != "session_expired" {
		t.Fatalf("код ошибки: %v", resp["code"])
	}
}
