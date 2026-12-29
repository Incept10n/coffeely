package server

// E2E закрытого онбординга владельцев: публичная заявка → проверка →
// создание владельца суперадмином после заключения договора → одноразовое
// приглашение с TTL → владелец сам задаёт пароль. Публичная регистрация
// владельцев закрыта.

import (
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
)

var inviteTokenRe = regexp.MustCompile(`invite\?token=([A-Za-z0-9_-]+)`)

func inviteTokenFromMail(t *testing.T, m *fakeMailer, email string) string {
	t.Helper()
	emails := m.sentEmails()
	// Идём с конца: при пересылке приглашения нужен самый свежий токен.
	for i := len(emails) - 1; i >= 0; i-- {
		e := emails[i]
		if e.to != email {
			continue
		}
		if match := inviteTokenRe.FindStringSubmatch(e.html); len(match) == 2 {
			return match[1]
		}
	}
	t.Fatalf("не нашли письмо с приглашением для %s: %+v", email, emails)
	return ""
}

func applicationBody(email string) map[string]any {
	return map[string]any{
		"brand_name":   "Кофейня у дома",
		"city":         "Москва",
		"contact_name": "Иванов Иван Иванович",
		"email":        email,
		"legal_status": "ip",
		"inn":          "123456789012",
		"consent":      true,
	}
}

func TestOwnerOnboardingE2E(t *testing.T) {
	e := newTestEnv(t)
	mail := &fakeMailer{}
	e.cfg.BillingContact = "admin@test.coffeely"
	e.handler = NewWithMailer(e.pool, e.cfg, mail)
	e.srv = httptest.NewServer(e.handler)
	t.Cleanup(e.srv.Close)

	// Публичная регистрация владельца закрыта.
	if status, _ := e.doJSON(t, "POST", "/owners/register", "",
		map[string]string{"email": uniqueEmail(), "password": "supersecret1"}); status != http.StatusNotFound && status != http.StatusMethodNotAllowed {
		t.Fatalf("POST /owners/register должен быть закрыт, получили %d", status)
	}

	// Заявка: без согласия и с плохим ИНН не принимается.
	bad := applicationBody("owner@coffee.test")
	bad["consent"] = false
	status, resp := e.doJSON(t, "POST", "/owner-applications", "", bad)
	if status != http.StatusBadRequest || resp["code"] != "consent_required" {
		t.Fatalf("заявка без согласия: %d: %v", status, resp)
	}
	bad = applicationBody("owner@coffee.test")
	bad["legal_status"] = "ooo"
	bad["inn"] = "123456789012" // у ООО 10 цифр
	if status, _ = e.doJSON(t, "POST", "/owner-applications", "", bad); status != http.StatusBadRequest {
		t.Fatalf("неверный ИНН для ООО: ждём 400, получили %d", status)
	}

	email := uniqueEmail()
	status, resp = e.doJSON(t, "POST", "/owner-applications", "", applicationBody(email))
	if status != http.StatusCreated || resp["id"] == "" || resp["status"] != "new" {
		t.Fatalf("заявка: %d: %v", status, resp)
	}
	appID := resp["id"].(string)

	// Уведомление администратору ушло.
	foundNotify := false
	for _, sent := range mail.sentEmails() {
		if sent.to == "admin@test.coffeely" && strings.Contains(sent.html, "Кофейня у дома") {
			foundNotify = true
		}
	}
	if !foundNotify {
		t.Fatalf("нет письма-уведомления о заявке: %+v", mail.sentEmails())
	}

	// Список заявок только с секретом.
	if status, _ := e.doJSON(t, "GET", "/internal/admin/owner-applications", "", nil); status != http.StatusUnauthorized {
		t.Fatalf("заявки без секрета: ждём 401, получили %d", status)
	}
	status, resp = doAdminRequest(t, e, "GET", "/internal/admin/owner-applications", nil)
	if status != http.StatusOK {
		t.Fatalf("список заявок: %d: %v", status, resp)
	}
	apps, _ := resp["applications"].([]any)
	if len(apps) != 1 || apps[0].(map[string]any)["id"] != appID {
		t.Fatalf("список заявок: %v", resp)
	}

	// Приглашение без подтверждения договора запрещено.
	status, resp = doAdminRequest(t, e, "POST", "/internal/admin/owner-applications/"+appID+"/invite",
		map[string]any{"contract_concluded": false})
	if status != http.StatusBadRequest || resp["code"] != "contract_not_concluded" {
		t.Fatalf("invite без договора: %d: %v", status, resp)
	}

	// Создаём владельца по заявке и отправляем приглашение.
	status, resp = doAdminRequest(t, e, "POST", "/internal/admin/owner-applications/"+appID+"/invite",
		map[string]any{"contract_concluded": true})
	if status != http.StatusCreated {
		t.Fatalf("invite: %d: %v", status, resp)
	}
	if resp["email_sent"] != true || resp["email"] != email {
		t.Fatalf("invite ответ: %v", resp)
	}
	ownerID, _ := resp["owner_id"].(string)
	if ownerID == "" {
		t.Fatalf("нет owner_id: %v", resp)
	}
	token := inviteTokenFromMail(t, mail, email)

	// Повторно пригласить по той же заявке нельзя.
	status, _ = doAdminRequest(t, e, "POST", "/internal/admin/owner-applications/"+appID+"/invite",
		map[string]any{"contract_concluded": true})
	if status != http.StatusConflict {
		t.Fatalf("повторный invite по заявке: ждём 409, получили %d", status)
	}

	// До активации приглашения входа по паролю нет.
	if status, _ := e.doJSON(t, "POST", "/owners/login", "",
		map[string]string{"email": email, "password": "supersecret1"}); status == http.StatusOK {
		t.Fatal("владелец без пароля не должен входить")
	}

	// Приглашение: валидное, неизвестное — 404.
	status, resp = e.doJSON(t, "GET", "/owners/invite/"+token, "", nil)
	if status != http.StatusOK || resp["email"] != email {
		t.Fatalf("invite info: %d: %v", status, resp)
	}
	if status, _ := e.doJSON(t, "GET", "/owners/invite/unknown-token", "", nil); status != http.StatusNotFound {
		t.Fatalf("неизвестное приглашение: ждём 404, получили %d", status)
	}

	// Слабый пароль не принимаем.
	status, resp = e.doJSON(t, "POST", "/owners/invite/accept", "",
		map[string]string{"token": token, "password": "short"})
	if status != http.StatusBadRequest || resp["code"] != "weak_password" {
		t.Fatalf("слабый пароль: %d: %v", status, resp)
	}

	// Владелец задаёт пароль сам — получает сессию.
	status, resp = e.doJSON(t, "POST", "/owners/invite/accept", "",
		map[string]string{"token": token, "password": "supersecret1"})
	if status != http.StatusOK {
		t.Fatalf("accept invite: %d: %v", status, resp)
	}
	ownerAccess, _ := tokensFrom(t, resp)
	if role, _ := resp["user"].(map[string]any)["role"].(string); role != "owner" {
		t.Fatalf("accept invite: роль %v", resp["user"])
	}

	// Одноразовость: повторное использование ссылки — 410.
	status, resp = e.doJSON(t, "POST", "/owners/invite/accept", "",
		map[string]string{"token": token, "password": "anothersecret1"})
	if status != http.StatusGone || resp["code"] != "invite_used" {
		t.Fatalf("повторное использование приглашения: %d: %v", status, resp)
	}

	// Активированному владельцу переслать приглашение уже нельзя.
	status, resp = doAdminRequest(t, e, "POST", "/internal/admin/owners/"+ownerID+"/invite", nil)
	if status != http.StatusConflict || resp["code"] != "owner_already_activated" {
		t.Fatalf("resend активированному: %d: %v", status, resp)
	}

	// Пароль работает для обычного входа в кабинет.
	status, resp = e.doJSON(t, "POST", "/owners/login", "",
		map[string]string{"email": email, "password": "supersecret1"})
	if status != http.StatusOK {
		t.Fatalf("owners/login после активации: %d: %v", status, resp)
	}

	// В кабинете владелец принимает оферту-договор (1.3) и политику ПД (2.1).
	status, resp = e.doJSON(t, "GET", "/legal/acceptance", ownerAccess, nil)
	if status != http.StatusOK {
		t.Fatalf("legal acceptance: %d", status)
	}
	pending := resp["pending"].([]any)
	if len(pending) != 2 {
		t.Fatalf("ожидали 2 документа к акцепту, получили %d: %v", len(pending), pending)
	}
	kinds := map[string]string{}
	for _, raw := range pending {
		d := raw.(map[string]any)
		kinds[d["kind"].(string)] = d["version"].(string)
	}
	if kinds["offer-owners"] != "1.3" || kinds["privacy"] != "2.1" {
		t.Fatalf("редакции документов: %v", kinds)
	}

	// Приглашение существующему владельцу (создание без заявки + повтор).
	email2 := uniqueEmail()
	status, resp = doAdminRequest(t, e, "POST", "/internal/admin/owners",
		map[string]any{"email": email2, "brand_name": "Вторая кофейня", "contract_concluded": true})
	if status != http.StatusCreated {
		t.Fatalf("создание владельца вручную: %d: %v", status, resp)
	}
	owner2, _ := resp["owner_id"].(string)
	token2 := inviteTokenFromMail(t, mail, email2)

	// Пересылка приглашения отзывает старое и присылает новое.
	status, resp = doAdminRequest(t, e, "POST", "/internal/admin/owners/"+owner2+"/invite", nil)
	if status != http.StatusOK {
		t.Fatalf("resend приглашения: %d: %v", status, resp)
	}
	if status, resp = e.doJSON(t, "POST", "/owners/invite/accept", "",
		map[string]string{"token": token2, "password": "supersecret1"}); status != http.StatusGone || resp["code"] != "invite_revoked" {
		t.Fatalf("старое приглашение после пересылки: %d: %v", status, resp)
	}
	token3 := inviteTokenFromMail(t, mail, email2)
	if token3 == token2 {
		t.Fatal("пересылка должна выпускать новый токен")
	}

	// Истёкшее приглашение — 410 invite_expired.
	sum := sha256.Sum256([]byte(token3))
	if _, err := e.pool.Exec(t.Context(), `
		UPDATE owner_invites SET expires_at = now() - interval '1 minute'
		WHERE token_hash = $1`, hex.EncodeToString(sum[:])); err != nil {
		t.Fatalf("состарить приглашение: %v", err)
	}
	status, resp = e.doJSON(t, "POST", "/owners/invite/accept", "",
		map[string]string{"token": token3, "password": "supersecret1"})
	if status != http.StatusGone || resp["code"] != "invite_expired" {
		t.Fatalf("истёкшее приглашение: %d: %v", status, resp)
	}
	if status, _ := e.doJSON(t, "GET", "/owners/invite/"+token3, "", nil); status != http.StatusGone {
		t.Fatalf("invite info истёкшего: ждём 410, получили %d", status)
	}

	// Заявка с email уже существующего владельца: понятный 409, а не «email занят».
	takenOwner, _ := createOwner(t, e)
	status, resp = e.doJSON(t, "POST", "/owner-applications", "", applicationBody(takenOwner))
	if status != http.StatusCreated {
		t.Fatalf("заявка с занятым email: %d: %v", status, resp)
	}
	appTaken := resp["id"].(string)
	status, resp = doAdminRequest(t, e, "POST", "/internal/admin/owner-applications/"+appTaken+"/invite",
		map[string]any{"contract_concluded": true})
	if status != http.StatusConflict || resp["code"] != "email_taken_owner" {
		t.Fatalf("invite с email владельца: %d: %v", status, resp)
	}
	// Заявка при этом остаётся новой — её можно отклонить или не трогать.
	status, resp = doAdminRequest(t, e, "GET", "/internal/admin/owner-applications", nil)
	if status != http.StatusOK {
		t.Fatalf("список заявок: %d", status)
	}

	// Отклонение заявки.
	email4 := uniqueEmail()
	status, resp = e.doJSON(t, "POST", "/owner-applications", "", applicationBody(email4))
	if status != http.StatusCreated {
		t.Fatalf("заявка 4: %d: %v", status, resp)
	}
	app4 := resp["id"].(string)
	status, resp = doAdminRequest(t, e, "POST", "/internal/admin/owner-applications/"+app4+"/reject",
		map[string]any{"note": "не наш формат"})
	if status != http.StatusOK || resp["status"] != "rejected" {
		t.Fatalf("reject заявки: %d: %v", status, resp)
	}
	status, _ = doAdminRequest(t, e, "POST", "/internal/admin/owner-applications/"+app4+"/invite",
		map[string]any{"contract_concluded": true})
	if status != http.StatusConflict {
		t.Fatalf("invite по отклонённой заявке: ждём 409, получили %d", status)
	}
}
