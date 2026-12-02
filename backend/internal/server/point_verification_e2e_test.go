package server

// E2E модерации точек: отклонение с причиной, повторная заявка и повторная
// проверка после правки адреса. Требует Postgres, как остальные e2e.

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestPointVerificationE2E(t *testing.T) {
	e := newTestEnv(t)
	e.srv = httptest.NewServer(e.handler)
	t.Cleanup(e.srv.Close)

	status, resp := e.doJSON(t, "POST", "/owners/register", "",
		map[string]string{"email": uniqueEmail(), "password": "supersecret1"})
	if status != http.StatusCreated {
		t.Fatalf("owners/register: %d: %v", status, resp)
	}
	ownerAccess, _ := tokensFrom(t, resp)

	status, resp = e.doJSON(t, "POST", "/admin/points", ownerAccess, map[string]any{
		"title": "Сомнительная точка", "address": "ул. Призрачная, 13",
		"lat": 55.7600, "lng": 37.6200,
		"work_start": "08:00", "work_end": "20:00",
	})
	if status != http.StatusCreated {
		t.Fatalf("создание точки: %d: %v", status, resp)
	}
	pointID, _ := resp["id"].(string)

	// Очередь модерации без секрета недоступна.
	if status, _ := e.doJSON(t, "GET", "/internal/admin/points/pending", "", nil); status != http.StatusUnauthorized {
		t.Fatalf("pending без секрета: ждём 401, получили %d", status)
	}

	// Отказ без причины не принимаем.
	status, resp = doAdminRequest(t, e, "POST", "/internal/admin/points/"+pointID+"/verify",
		map[string]any{"decision": "reject"})
	if status != http.StatusBadRequest {
		t.Fatalf("reject без причины: ждём 400, получили %d: %v", status, resp)
	}

	// Неизвестное решение — 400.
	status, _ = doAdminRequest(t, e, "POST", "/internal/admin/points/"+pointID+"/verify",
		map[string]any{"decision": "maybe"})
	if status != http.StatusBadRequest {
		t.Fatalf("неизвестное решение: ждём 400, получили %d", status)
	}

	// Отклоняем с причиной.
	status, resp = doAdminRequest(t, e, "POST", "/internal/admin/points/"+pointID+"/verify",
		map[string]any{"decision": "reject", "note": "по адресу нет кофейни"})
	if status != http.StatusOK {
		t.Fatalf("reject: %d: %v", status, resp)
	}
	if resp["verification_status"] != "rejected" {
		t.Fatalf("статус после reject: %v", resp["verification_status"])
	}

	// Владелец видит отказ и причину, гость точку не видит.
	status, resp = e.doJSON(t, "GET", "/admin/points", ownerAccess, nil)
	if status != http.StatusOK {
		t.Fatalf("admin/points: %d", status)
	}
	owned, ok := findPoint(resp["points"], pointID)
	if !ok {
		t.Fatalf("отклонённая точка должна оставаться у владельца: %v", resp)
	}
	if owned["verification_status"] != "rejected" || owned["verification_note"] != "по адресу нет кофейни" {
		t.Fatalf("владельцу не видна причина отказа: %v", owned)
	}
	client := registerClient(t, e)
	status, resp = e.doJSON(t, "GET", "/points", client, nil)
	if status != http.StatusOK {
		t.Fatalf("points: %d", status)
	}
	if _, ok := findPoint(resp["points"], pointID); ok {
		t.Fatal("отклонённая точка не должна быть видна гостю")
	}

	// Повторная заявка: pending, причина очищена.
	status, resp = e.doJSON(t, "POST", "/admin/points/"+pointID+"/resubmit", ownerAccess, nil)
	if status != http.StatusOK {
		t.Fatalf("resubmit: %d: %v", status, resp)
	}
	if resp["verification_status"] != "pending" || resp["verification_note"] != "" {
		t.Fatalf("resubmit не сбросил статус: %v", resp)
	}
	// Повторно отправить pending нельзя.
	status, _ = e.doJSON(t, "POST", "/admin/points/"+pointID+"/resubmit", ownerAccess, nil)
	if status != http.StatusConflict {
		t.Fatalf("resubmit pending: ждём 409, получили %d", status)
	}

	// Подтверждаем и проверяем, что правка названия не снимает подтверждение.
	status, _ = doAdminRequest(t, e, "POST", "/internal/admin/points/"+pointID+"/verify",
		map[string]any{"decision": "approve"})
	if status != http.StatusOK {
		t.Fatalf("approve: %d", status)
	}
	status, resp = e.doJSON(t, "PATCH", "/admin/points/"+pointID, ownerAccess,
		map[string]any{"title": "Точка переименована"})
	if status != http.StatusOK {
		t.Fatalf("PATCH названия: %d: %v", status, resp)
	}
	if resp["verification_status"] != "approved" {
		t.Fatalf("правка названия не должна снимать подтверждение: %v", resp["verification_status"])
	}

	// Правка адреса возвращает точку на проверку.
	status, resp = e.doJSON(t, "PATCH", "/admin/points/"+pointID, ownerAccess,
		map[string]any{"address": "ул. Настоящая, 1"})
	if status != http.StatusOK {
		t.Fatalf("PATCH адреса: %d: %v", status, resp)
	}
	if resp["verification_status"] != "pending" {
		t.Fatalf("правка адреса должна вернуть pending: %v", resp["verification_status"])
	}
}
