package server

// E2E: модерация адреса точки больше не блокирует владельца — аккаунт
// создаётся по заявке после проверки и заключения договора, поэтому точка
// создаётся сразу подтверждённой. Остаётся только гейт оплаты/триала.
// Ручная очередь модерации остаётся для старых pending-точек.

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestPointAutoApprovedE2E(t *testing.T) {
	e := newTestEnv(t)
	e.srv = httptest.NewServer(e.handler)
	t.Cleanup(e.srv.Close)

	_, ownerAccess := createOwner(t, e)

	status, resp := e.doJSON(t, "POST", "/admin/points", ownerAccess, map[string]any{
		"title": "Новая точка", "address": "ул. Настоящая, 1",
		"lat": 55.7600, "lng": 37.6200,
		"work_start": "00:00", "work_end": "23:59",
	})
	if status != http.StatusCreated {
		t.Fatalf("создание точки: %d: %v", status, resp)
	}
	pointID, _ := resp["id"].(string)
	if resp["verification_status"] != "approved" {
		t.Fatalf("точка должна быть сразу approved: %v", resp["verification_status"])
	}

	// Очередь модерации без секрета недоступна, с секретом — пуста.
	if status, _ := e.doJSON(t, "GET", "/internal/admin/points/pending", "", nil); status != http.StatusUnauthorized {
		t.Fatalf("pending без секрета: ждём 401, получили %d", status)
	}
	status, resp = doAdminRequest(t, e, "GET", "/internal/admin/points/pending", nil)
	if status != http.StatusOK {
		t.Fatalf("pending points: %d: %v", status, resp)
	}
	if queue, _ := resp["points"].([]any); len(queue) != 0 {
		t.Fatalf("очередь модерации должна быть пуста: %v", resp)
	}

	// Правка адреса не снимает подтверждение.
	status, resp = e.doJSON(t, "PATCH", "/admin/points/"+pointID, ownerAccess,
		map[string]any{"address": "ул. Настоящая, 2"})
	if status != http.StatusOK {
		t.Fatalf("PATCH адреса: %d: %v", status, resp)
	}
	if resp["verification_status"] != "approved" {
		t.Fatalf("правка адреса не должна возвращать pending: %v", resp["verification_status"])
	}

	// Решение по точке в ручной очереди (для старых pending) по-прежнему
	// требует причину для отказа.
	status, _ = doAdminRequest(t, e, "POST", "/internal/admin/points/"+pointID+"/verify",
		map[string]any{"decision": "reject"})
	if status != http.StatusBadRequest {
		t.Fatalf("reject без причины: ждём 400, получили %d", status)
	}
}
