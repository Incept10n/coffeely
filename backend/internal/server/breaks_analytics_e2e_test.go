package server

// E2E: перерыв бариста, доказательства согласия и аналитика владельца/платформы.

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Incept10n/coffeely/backend/internal/auth"
)

func TestBaristaBreakE2E(t *testing.T) {
	e := newTestEnv(t)
	e.srv = httptest.NewServer(e.handler)
	t.Cleanup(e.srv.Close)

	pointID, menuA, _, baristaAccess, clientAccess := seedKDS(t, e)

	status, resp := e.doJSON(t, "POST", "/barista/points/"+pointID+"/break", baristaAccess,
		map[string]any{"minutes": 15})
	if status != http.StatusOK || resp["active"] != true {
		t.Fatalf("start break: %d %v", status, resp)
	}
	if left, _ := resp["seconds_left"].(float64); left <= 0 {
		t.Fatalf("start break: seconds_left должен быть > 0: %v", resp)
	}

	// Гость видит точку закрытой на перерыве и точное время до конца.
	status, resp = e.doJSON(t, "GET", "/points", clientAccess, nil)
	if status != http.StatusOK {
		t.Fatalf("points: %d %v", status, resp)
	}
	var load map[string]any
	for _, raw := range resp["points"].([]any) {
		p := raw.(map[string]any)
		if p["id"] == pointID {
			load = p["load"].(map[string]any)
		}
	}
	if load == nil {
		t.Fatal("точка не найдена в /points")
	}
	if load["is_open"] != false || load["on_break"] != true {
		t.Fatalf("на перерыве точка должна быть закрыта: %v", load)
	}
	if opens, _ := load["opens_at"].(string); opens == "" {
		t.Fatalf("на перерыве должен быть opens_at: %v", load)
	}
	if left, _ := load["break_seconds_left"].(float64); left <= 0 {
		t.Fatalf("break_seconds_left должен быть > 0: %v", load)
	}

	// Заказ на перерыве отклоняется тем же кодом, что и статический перерыв.
	status, resp = e.doJSON(t, "POST", "/orders", clientAccess, map[string]any{
		"point_id": pointID,
		"items":    []map[string]any{{"menu_item_id": menuA, "qty": 1}},
	})
	if status != http.StatusConflict || resp["code"] != "point_on_break" {
		t.Fatalf("заказ на перерыве: ждём 409 point_on_break, получили %d %v", status, resp)
	}

	status, resp = e.doJSON(t, "GET", "/barista/queue?point_id="+pointID, baristaAccess, nil)
	if status != http.StatusOK {
		t.Fatalf("queue: %d %v", status, resp)
	}
	if br, ok := resp["break"].(map[string]any); !ok || br["active"] != true {
		t.Fatalf("queue должен отдавать активный перерыв: %v", resp["break"])
	}

	// Вышли с перерыва — точка снова принимает заказы.
	status, resp = e.doJSON(t, "DELETE", "/barista/points/"+pointID+"/break", baristaAccess, nil)
	if status != http.StatusOK || resp["active"] == true {
		t.Fatalf("end break: %d %v", status, resp)
	}
	if status, resp := e.doJSON(t, "POST", "/orders", clientAccess, map[string]any{
		"point_id": pointID,
		"items":    []map[string]any{{"menu_item_id": menuA, "qty": 1}},
	}); status != http.StatusCreated {
		t.Fatalf("заказ после перерыва: %d %v", status, resp)
	}
}

func TestLegalAcceptanceAndAdminAnalyticsE2E(t *testing.T) {
	e := newTestEnv(t)
	e.srv = httptest.NewServer(e.handler)
	t.Cleanup(e.srv.Close)
	ctx := context.Background()

	pointID, menuA, _, baristaAccess, clientAccess := seedKDS(t, e)

	// Гость принимает документы — сервер обязан записать IP и User-Agent.
	status, resp := e.doJSON(t, "POST", "/legal/acceptance", clientAccess, map[string]any{})
	if status != http.StatusOK {
		t.Fatalf("accept legal: %d %v", status, resp)
	}
	var ip, ua string
	if err := e.pool.QueryRow(ctx,
		`SELECT ip, user_agent FROM legal_acceptances ORDER BY accepted_at DESC LIMIT 1`,
	).Scan(&ip, &ua); err != nil {
		t.Fatalf("legal_acceptances: %v", err)
	}
	if ip == "" {
		t.Fatal("акцепт должен сохранять IP")
	}
	if ua == "" {
		t.Fatal("акцепт должен сохранять User-Agent")
	}

	// Один выданный заказ и одна отмена с причиной — для аналитики.
	order := makeOrder(t, e, clientAccess, pointID, menuA, "")
	orderID := order["id"].(string)
	for _, next := range []string{"in_production", "ready", "given_out"} {
		if status, resp := e.doJSON(t, "POST", "/barista/orders/"+orderID+"/status", baristaAccess,
			map[string]string{"status": next}); status != http.StatusOK {
			t.Fatalf("переход %s: %d %v", next, status, resp)
		}
	}
	second := makeOrder(t, e, clientAccess, pointID, menuA, "")
	status, resp = e.doJSON(t, "POST", "/barista/orders/"+second["id"].(string)+"/status", baristaAccess,
		map[string]string{"status": "cancelled", "reason": "закончилось молоко"})
	if status != http.StatusOK {
		t.Fatalf("cancel order: %d %v", status, resp)
	}

	var ownerID string
	if err := e.pool.QueryRow(ctx, `SELECT owner_id FROM points WHERE id = $1`, pointID).Scan(&ownerID); err != nil {
		t.Fatalf("owner id: %v", err)
	}
	ownerAccess, err := auth.IssueAccessToken(e.cfg, ownerID, "owner", "owner-analytics@test.coffeely")
	if err != nil {
		t.Fatalf("owner token: %v", err)
	}

	status, resp = e.doJSON(t, "GET", "/admin/analytics?days=30", ownerAccess, nil)
	if status != http.StatusOK {
		t.Fatalf("owner analytics: %d %v", status, resp)
	}
	totals := resp["totals"].(map[string]any)
	if given, _ := totals["given_out"].(float64); given < 1 {
		t.Fatalf("owner analytics: ожидали выданный заказ: %v", totals)
	}
	reasons := resp["cancel_reasons"].([]any)
	if len(reasons) == 0 || reasons[0].(map[string]any)["reason"] != "закончилось молоко" {
		t.Fatalf("owner analytics: нет причины отмены: %v", resp["cancel_reasons"])
	}
	// Отмена конкретного заказа должна быть с автором: владелец видит, какой
	// именно бариста нажал «Отменить», а не только агрегат причин.
	cancellations := resp["cancellations"].([]any)
	if len(cancellations) == 0 {
		t.Fatalf("owner analytics: нет списка отмен: %v", resp["cancellations"])
	}
	c0 := cancellations[0].(map[string]any)
	if c0["reason"] != "закончилось молоко" {
		t.Fatalf("owner analytics: причина отмены в списке: %v", c0)
	}
	if c0["actor_role"] != "barista" || c0["actor"] == "" {
		t.Fatalf("owner analytics: автор отмены не бариста: %v", c0)
	}
	if pts := resp["points"].([]any); len(pts) != 1 {
		t.Fatalf("owner analytics: ожидали 1 точку, получили %d", len(pts))
	}
	// График «заказы по дням» питается из daily: сумма по дням должна совпадать
	// с числом созданных заказов, иначе столбцы будут пустыми.
	var dailyOrders float64
	for _, raw := range resp["daily"].([]any) {
		dailyOrders += raw.(map[string]any)["orders"].(float64)
	}
	if dailyOrders < 2 {
		t.Fatalf("owner analytics: daily не содержит заказов: %v", resp["daily"])
	}
	// Рейтинг барист: заказ, выданный баристой, должен быть приписан ему по
	// событию given_out — иначе в CSV не будет «кто больше продал».
	baristas, _ := resp["baristas"].([]any)
	if len(baristas) == 0 {
		t.Fatalf("owner analytics: пустой рейтинг барист: %v", resp["baristas"])
	}
	sold := baristas[0].(map[string]any)
	if orders, _ := sold["orders"].(float64); orders < 1 {
		t.Fatalf("owner analytics: у баристы нет выданных заказов: %v", sold)
	}
	if revenue, _ := sold["revenue_minor"].(float64); revenue < 1 {
		t.Fatalf("owner analytics: у баристы нет выручки: %v", sold)
	}

	// Внутренняя админка: причины отмен и согласия.
	status, resp = doSecretJSON(t, e, "GET", "/internal/admin/analytics?days=30")
	if status != http.StatusOK {
		t.Fatalf("superadmin analytics: %d %v", status, resp)
	}
	if cr := resp["cancel_reasons"].([]any); len(cr) == 0 {
		t.Fatal("superadmin analytics: нет причин отмен")
	}
	if cl := resp["cancellations"].([]any); len(cl) == 0 {
		t.Fatal("superadmin analytics: нет списка отмен")
	}

	status, resp = doSecretJSON(t, e, "GET", "/internal/admin/legal-acceptances?days=30")
	if status != http.StatusOK {
		t.Fatalf("legal acceptances: %d %v", status, resp)
	}
	rows := resp["rows"].([]any)
	if len(rows) == 0 {
		t.Fatal("legal acceptances: пусто")
	}
	if got := rows[0].(map[string]any); got["ip"] == "" || got["user_agent"] == "" {
		t.Fatalf("legal acceptances: нет ip/user_agent: %v", got)
	}
}

func doSecretJSON(t *testing.T, e *testEnv, method, path string) (int, map[string]any) {
	t.Helper()
	req, err := http.NewRequest(method, e.srv.URL+path, nil)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	req.Header.Set("X-Admin-Secret", e.cfg.AdminCRMSecret)
	resp, err := e.srv.Client().Do(req)
	if err != nil {
		t.Fatalf("do request: %v", err)
	}
	defer resp.Body.Close()
	var out map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&out)
	return resp.StatusCode, out
}
