package server

// E2E биллинга: два гейта (verified + paid), пробный месяц, заявка «я оплатил»
// и подтверждение суперадмином. Требует Postgres, как остальные e2e.

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestBillingGatesE2E(t *testing.T) {
	e := newTestEnv(t)
	e.srv = httptest.NewServer(e.handler)
	t.Cleanup(e.srv.Close)
	ctx := context.Background()

	status, resp := e.doJSON(t, "POST", "/owners/register", "",
		map[string]string{"email": uniqueEmail(), "password": "supersecret1"})
	if status != http.StatusCreated {
		t.Fatalf("owners/register: %d: %v", status, resp)
	}
	ownerAccess, _ := tokensFrom(t, resp)

	status, resp = e.doJSON(t, "POST", "/admin/points", ownerAccess, map[string]any{
		"title": "Оплачиваемая точка", "address": "ул. Платная, 1",
		"lat": 55.7558, "lng": 37.6173,
		"work_start": "00:00", "work_end": "23:59",
		"menu": []map[string]any{
			{"title": "Капучино", "price_minor": 25000, "prep_seconds": 180},
		},
	})
	if status != http.StatusCreated {
		t.Fatalf("создание точки: %d: %v", status, resp)
	}
	pointID, _ := resp["id"].(string)
	useMiddayTimezone(t, e, pointID)
	if code, _ := resp["payment_code"].(string); !strings.HasPrefix(code, "CF-") {
		t.Fatalf("у точки нет кода платежа: %v", resp)
	}
	status, resp = e.doJSON(t, "GET", "/admin/points/"+pointID+"/menu", ownerAccess, nil)
	if status != http.StatusOK {
		t.Fatalf("меню точки: %d: %v", status, resp)
	}
	menuAny, _ := resp["items"].([]any)
	if len(menuAny) != 1 {
		t.Fatalf("меню не создалось: %v", resp)
	}
	menuID, _ := menuAny[0].(map[string]any)["id"].(string)

	// Модерация: адрес подтверждён, но оплаты ещё нет — точка скрыта.
	if status, resp = doAdminRequest(t, e, "POST", "/internal/admin/points/"+pointID+"/verify",
		map[string]any{"decision": "approve"}); status != http.StatusOK {
		t.Fatalf("approve: %d: %v", status, resp)
	}
	guest := registerClient(t, e)
	status, resp = e.doJSON(t, "GET", "/points", guest, nil)
	if status != http.StatusOK {
		t.Fatalf("points: %d", status)
	}
	if _, ok := findPoint(resp["points"], pointID); ok {
		t.Fatal("подтверждённая, но неоплаченная точка не должна быть видна гостю")
	}
	status, resp = e.doJSON(t, "POST", "/orders", guest, map[string]any{
		"point_id": pointID,
		"items":    []map[string]any{{"menu_item_id": menuID, "qty": 1}},
	})
	if status != http.StatusConflict || resp["code"] != "point_unpaid" {
		t.Fatalf("заказ на неоплаченной точке: ждём 409 point_unpaid, получили %d: %v", status, resp)
	}

	// Пробный месяц: точка появляется у гостя и принимает заказы.
	status, resp = e.doJSON(t, "POST", "/admin/points/"+pointID+"/trial", ownerAccess, nil)
	if status != http.StatusOK {
		t.Fatalf("trial: %d: %v", status, resp)
	}
	if resp["status"] != "trial" || resp["trial_used"] != true {
		t.Fatalf("после trial: %v", resp)
	}
	status, resp = e.doJSON(t, "POST", "/admin/points/"+pointID+"/trial", ownerAccess, nil)
	if status != http.StatusConflict || resp["code"] != "trial_already_used" {
		t.Fatalf("повторный trial: ждём 409 trial_already_used, получили %d: %v", status, resp)
	}
	status, resp = e.doJSON(t, "GET", "/points", guest, nil)
	if _, ok := findPoint(resp["points"], pointID); !ok {
		t.Fatal("точка на триале должна быть видна гостю")
	}
	status, resp = e.doJSON(t, "POST", "/orders", guest, map[string]any{
		"point_id": pointID,
		"items":    []map[string]any{{"menu_item_id": menuID, "qty": 1}},
	})
	if status != http.StatusCreated {
		t.Fatalf("заказ на триале: %d: %v", status, resp)
	}

	// Кабинет: реквизиты, точка и пустая история.
	status, resp = e.doJSON(t, "GET", "/admin/billing", ownerAccess, nil)
	if status != http.StatusOK {
		t.Fatalf("admin/billing: %d: %v", status, resp)
	}
	billingPoints, _ := resp["points"].([]any)
	if len(billingPoints) != 1 {
		t.Fatalf("admin/billing: ждём одну точку: %v", resp)
	}
	if bp := billingPoints[0].(map[string]any); bp["payment_code"] == "" || bp["amount_minor"] != float64(150000) {
		t.Fatalf("admin/billing: код или сумма: %v", bp)
	}

	// «Я оплатил» → claimed. Точка не активируется сама.
	status, resp = e.doJSON(t, "POST", "/admin/points/"+pointID+"/claim-payment", ownerAccess,
		map[string]any{"comment": "перевод с карты 2200"})
	if status != http.StatusCreated {
		t.Fatalf("claim-payment: %d: %v", status, resp)
	}
	paymentID, _ := resp["id"].(string)
	if resp["status"] != "claimed" {
		t.Fatalf("claim-payment: статус %v", resp["status"])
	}

	// Очередь суперадмина: заявка видна.
	status, resp = doAdminRequest(t, e, "GET", "/internal/admin/billing?status=claimed", nil)
	if status != http.StatusOK {
		t.Fatalf("internal billing: %d: %v", status, resp)
	}
	payments, _ := resp["payments"].([]any)
	if len(payments) != 1 || payments[0].(map[string]any)["id"] != paymentID {
		t.Fatalf("заявка не попала в очередь: %v", resp)
	}
	summary, _ := resp["summary"].(map[string]any)
	if summary["claimed"] != float64(1) {
		t.Fatalf("сводка claimed: %v", summary)
	}

	// Подтверждение: paid_until двигается, точка active.
	status, resp = doAdminRequest(t, e, "POST", "/internal/admin/payments/"+paymentID+"/confirm",
		map[string]any{"receipt_no": "НПД-42"})
	if status != http.StatusOK || resp["status"] != "confirmed" {
		t.Fatalf("confirm: %d: %v", status, resp)
	}
	status, resp = e.doJSON(t, "GET", "/admin/billing", ownerAccess, nil)
	if status != http.StatusOK {
		t.Fatalf("admin/billing после confirm: %d", status)
	}
	billingPoints, _ = resp["points"].([]any)
	bp := billingPoints[0].(map[string]any)
	if bp["status"] != "active" || bp["paid_until"] == "" {
		t.Fatalf("после confirm точка должна быть active: %v", bp)
	}
	payments, _ = resp["payments"].([]any)
	if len(payments) != 1 || payments[0].(map[string]any)["receipt_no"] != "НПД-42" {
		t.Fatalf("история платежей: %v", resp["payments"])
	}

	// Просрочка: сразу после окончания периода (без грейса) точка скрыта,
	// статус suspended, заказ отклоняется.
	if _, err := e.pool.Exec(ctx,
		`UPDATE points SET paid_until = current_date - 1, trial_ends_at = now() - interval '1 day'
		 WHERE id = $1`, pointID); err != nil {
		t.Fatalf("просрочка: %v", err)
	}
	status, resp = e.doJSON(t, "GET", "/admin/billing", ownerAccess, nil)
	if status != http.StatusOK {
		t.Fatalf("admin/billing после окончания периода: %d", status)
	}
	billingPoints, _ = resp["points"].([]any)
	if bp := billingPoints[0].(map[string]any); bp["status"] != "suspended" {
		t.Fatalf("после окончания периода точка должна быть suspended: %v", bp)
	}
	status, resp = e.doJSON(t, "GET", "/points", guest, nil)
	if _, ok := findPoint(resp["points"], pointID); ok {
		t.Fatal("просроченная точка не должна быть видна гостю")
	}
	if status != http.StatusOK {
		t.Fatalf("points: %d", status)
	}
	status, resp = e.doJSON(t, "POST", "/orders", guest, map[string]any{
		"point_id": pointID,
		"items":    []map[string]any{{"menu_item_id": menuID, "qty": 1}},
	})
	if status != http.StatusConflict || resp["code"] != "point_unpaid" {
		t.Fatalf("заказ на просроченной точке: ждём 409 point_unpaid, получили %d: %v", status, resp)
	}

	// Ручная отметка суперадмина возвращает точку в работу.
	status, resp = doAdminRequest(t, e, "POST", "/internal/admin/points/"+pointID+"/grant",
		map[string]any{"months": 1, "receipt_no": "НПД-43", "note": "перевод найден вручную"})
	if status != http.StatusCreated {
		t.Fatalf("grant: %d: %v", status, resp)
	}
	status, resp = e.doJSON(t, "GET", "/points", guest, nil)
	if _, ok := findPoint(resp["points"], pointID); !ok {
		t.Fatal("после ручной отметки точка должна быть видна")
	}

	// Отклонение заявки не двигает paid_until.
	status, resp = e.doJSON(t, "POST", "/admin/points/"+pointID+"/claim-payment", ownerAccess, nil)
	if status != http.StatusCreated {
		t.Fatalf("вторая заявка: %d: %v", status, resp)
	}
	secondID, _ := resp["id"].(string)
	status, resp = doAdminRequest(t, e, "POST", "/internal/admin/payments/"+secondID+"/reject",
		map[string]any{"note": "перевод не найден"})
	if status != http.StatusOK || resp["status"] != "rejected" {
		t.Fatalf("reject: %d: %v", status, resp)
	}
	status, resp = e.doJSON(t, "GET", "/admin/billing", ownerAccess, nil)
	if status != http.StatusOK {
		t.Fatalf("admin/billing после reject: %d", status)
	}
	billingPoints, _ = resp["points"].([]any)
	if bp := billingPoints[0].(map[string]any); bp["status"] != "active" {
		t.Fatalf("reject не должен снимать оплату: %v", bp)
	}
}
