package server

// E2E: гость отменяет заказ до перевода в производство.

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestClientCancelOrderE2E(t *testing.T) {
	e := newTestEnv(t)
	e.srv = httptest.NewServer(e.handler)
	t.Cleanup(e.srv.Close)

	pointID, menuA, _, baristaAccess, clientAccess := seedKDS(t, e)

	order := makeOrder(t, e, clientAccess, pointID, menuA, "")
	orderID := order["id"].(string)

	// Чужой клиент не может отменить заказ.
	_, other := e.doJSON(t, "POST", "/auth/register", "", map[string]string{"email": uniqueEmail(), "password": "supersecret1"})
	otherAccess, _ := tokensFrom(t, other)
	if status, _ := e.doJSON(t, "POST", "/orders/"+orderID+"/cancel", otherAccess, nil); status != http.StatusForbidden {
		t.Fatalf("чужой клиент отменяет заказ: ждём 403, получили %d", status)
	}

	// Свой заказ в статусе paid отменяется, причина гостя видна гостю и баристе.
	status, resp := e.doJSON(t, "POST", "/orders/"+orderID+"/cancel", clientAccess,
		map[string]string{"reason": "передумал"})
	if status != http.StatusOK {
		t.Fatalf("отмена гостем: статус %d: %v", status, resp)
	}
	if resp["status"] != "cancelled" {
		t.Fatalf("статус после отмены: %v", resp["status"])
	}
	if resp["cancel_reason"] != "передумал" {
		t.Fatalf("причина отмены: %v", resp["cancel_reason"])
	}

	// Заказ ушёл из активной очереди KDS.
	status, queue := e.doJSON(t, "GET", "/barista/queue", baristaAccess, nil)
	if status != http.StatusOK {
		t.Fatalf("queue: %d", status)
	}
	for _, raw := range queue["orders"].([]any) {
		entry := raw.(map[string]any)
		if entry["id"] == orderID && entry["status"] == "paid" {
			t.Fatalf("отменённый заказ остался в очереди: %v", entry)
		}
	}

	// Повторная отмена уже отменённого заказа невозможна.
	if status, _ := e.doJSON(t, "POST", "/orders/"+orderID+"/cancel", clientAccess, nil); status != http.StatusConflict {
		t.Fatalf("повторная отмена: ждём 409, получили %d", status)
	}

	// После перевода в производство гость отменить не может.
	second := makeOrder(t, e, clientAccess, pointID, menuA, "")
	secondID := second["id"].(string)
	if status, _ := e.doJSON(t, "POST", "/barista/orders/"+secondID+"/status", baristaAccess, map[string]string{"status": "in_production"}); status != http.StatusOK {
		t.Fatalf("перевод в производство: %d", status)
	}
	if status, _ := e.doJSON(t, "POST", "/orders/"+secondID+"/cancel", clientAccess, nil); status != http.StatusConflict {
		t.Fatalf("отмена после старта производства: ждём 409, получили %d", status)
	}

	// Бариста отменить заказ клиента этим эндпоинтом не может.
	if status, _ := e.doJSON(t, "POST", "/orders/"+secondID+"/cancel", baristaAccess, nil); status != http.StatusForbidden {
		t.Fatalf("бариста через клиентский эндпоинт: ждём 403, получили %d", status)
	}
}
