package server

// E2E-тесты графика бариста и статуса «утилизирован».

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/Incept10n/coffeely/backend/internal/auth"
)

func seedOwnedPoint(t *testing.T, e *testEnv, ownerID, title string) (pointID, menuID string) {
	t.Helper()
	ctx := context.Background()
	if err := e.pool.QueryRow(ctx,
		`INSERT INTO points (title, address, capacity_config, verification_status, owner_id, paid_until)
		 VALUES ($1, 'ул. Тестовая 1', '{"work_start":"00:00","work_end":"24:00"}', 'approved', $2, current_date + 30)
		 RETURNING id`,
		title, ownerID,
	).Scan(&pointID); err != nil {
		t.Fatalf("seed point %s: %v", title, err)
	}
	if err := e.pool.QueryRow(ctx,
		`INSERT INTO menu_items (point_id, title, price_minor, prep_seconds)
		 VALUES ($1, 'Капучино', 25000, 180) RETURNING id`, pointID,
	).Scan(&menuID); err != nil {
		t.Fatalf("seed menu %s: %v", title, err)
	}
	return pointID, menuID
}

// График ведёт баристу на другую точку: точка из графика становится
// доступной, старая основная — нет; точка без смены закрыта для гостей.
func TestBaristaShiftsE2E(t *testing.T) {
	e := newTestEnv(t)
	e.srv = httptest.NewServer(e.handler)
	t.Cleanup(e.srv.Close)
	ctx := context.Background()

	var ownerID string
	if err := e.pool.QueryRow(ctx,
		`INSERT INTO users (email, role, password_hash, cancel_enabled)
		 VALUES ($1, 'owner', $2, true) RETURNING id`,
		uniqueEmail(), "$argon2id$v=19$m=65536,t=3,p=4$AAAAAAAAAAAAAAAAAAAAAA$AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA",
	).Scan(&ownerID); err != nil {
		t.Fatalf("seed owner: %v", err)
	}
	ownerAccess, err := auth.IssueAccessToken(e.cfg, ownerID, "owner", "owner-shifts@test.coffeely")
	if err != nil {
		t.Fatalf("owner token: %v", err)
	}
	pointA, _ := seedOwnedPoint(t, e, ownerID, "Основная точка")
	pointB, menuB := seedOwnedPoint(t, e, ownerID, "Точка по графику")
	// Рабочий день точки — в её таймзоне. Полуденная зона делает тест
	// независимым от времени прогона: перед полуночью окно выдачи уже не
	// помещается в рабочий день и заказ получает 409 point_closing.
	loc := useMiddayTimezone(t, e, pointA)
	useMiddayTimezone(t, e, pointB)

	var baristaID string
	if err := e.pool.QueryRow(ctx,
		`INSERT INTO users (email, role, password_hash) VALUES ($1, 'barista', $2) RETURNING id`,
		uniqueEmail(), "$argon2id$v=19$m=65536,t=3,p=4$AAAAAAAAAAAAAAAAAAAAAA$AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA",
	).Scan(&baristaID); err != nil {
		t.Fatalf("seed barista: %v", err)
	}
	if _, err := e.pool.Exec(ctx,
		`INSERT INTO barista_points (user_id, point_id) VALUES ($1, $2)`, baristaID, pointA,
	); err != nil {
		t.Fatalf("seed barista point: %v", err)
	}
	baristaAccess, err := auth.IssueAccessToken(e.cfg, baristaID, "barista", "barista-shifts@test.coffeely")
	if err != nil {
		t.Fatalf("barista token: %v", err)
	}

	status, resp := e.doJSON(t, "POST", "/auth/register", "", map[string]string{"email": uniqueEmail(), "password": "supersecret1"})
	if status != http.StatusCreated {
		t.Fatalf("register client: %d", status)
	}
	clientAccess, _ := tokensFrom(t, resp)

	nowLocal := time.Now().In(loc)
	today := nowLocal.Format("2006-01-02")
	tomorrow := nowLocal.AddDate(0, 0, 1).Format("2006-01-02")

	// Пока графика нет вообще, основная точка работает по часам.
	status, resp = e.doJSON(t, "GET", "/points", clientAccess, nil)
	if status != http.StatusOK {
		t.Fatalf("points без графика: %d %v", status, resp)
	}
	for _, raw := range resp["points"].([]any) {
		p := raw.(map[string]any)
		if p["id"] == pointA && p["load"].(map[string]any)["is_open"] != true {
			t.Fatal("точка без графика должна работать по рабочим часам")
		}
	}

	// Смена только завтра: сегодня точка B закрыта для гостей.
	status, resp = e.doJSON(t, "POST", "/admin/baristas/"+baristaID+"/shifts", ownerAccess, map[string]string{
		"point_id": pointB, "work_date": tomorrow, "starts_at": "00:00", "ends_at": "24:00",
	})
	if status != http.StatusCreated {
		t.Fatalf("create shift tomorrow: %d %v", status, resp)
	}

	status, resp = e.doJSON(t, "GET", "/admin/baristas/"+baristaID+"/shifts?from="+today+"&to="+tomorrow, ownerAccess, nil)
	if status != http.StatusOK {
		t.Fatalf("list shifts: %d %v", status, resp)
	}
	if got := len(resp["shifts"].([]any)); got != 1 {
		t.Fatalf("list shifts: ожидали 1, получили %d", got)
	}

	status, resp = e.doJSON(t, "GET", "/points", clientAccess, nil)
	if status != http.StatusOK {
		t.Fatalf("points: %d %v", status, resp)
	}
	var closed bool
	for _, raw := range resp["points"].([]any) {
		p := raw.(map[string]any)
		if p["id"] == pointB {
			closed = p["load"].(map[string]any)["is_open"] == false
		}
	}
	if !closed {
		t.Fatal("точка со сменой только завтра должна быть закрыта сегодня")
	}

	status, resp = e.doJSON(t, "POST", "/orders", clientAccess, map[string]any{
		"point_id": pointB,
		"items":    []map[string]any{{"menu_item_id": menuB, "qty": 1}},
	})
	if status != http.StatusConflict || resp["code"] != "point_closed" {
		t.Fatalf("заказ в закрытую точку: ждём 409 point_closed, получили %d %v", status, resp)
	}

	// Добавляем смену на сегодня — точка открывается.
	status, resp = e.doJSON(t, "POST", "/admin/baristas/"+baristaID+"/shifts", ownerAccess, map[string]string{
		"point_id": pointB, "work_date": today, "starts_at": "00:00", "ends_at": "24:00",
	})
	if status != http.StatusCreated {
		t.Fatalf("create shift today: %d %v", status, resp)
	}

	// Бариста видит только точку из сегодняшней смены, а не основную.
	status, resp = e.doJSON(t, "GET", "/barista/points", baristaAccess, nil)
	if status != http.StatusOK {
		t.Fatalf("barista points: %d %v", status, resp)
	}
	list := resp["points"].([]any)
	if len(list) != 1 {
		t.Fatalf("barista points: ожидали 1 точку, получили %d: %v", len(list), list)
	}
	if id := list[0].(map[string]any)["id"]; id != pointB {
		t.Fatalf("barista points: ожидали точку по графику %s, получили %v", pointB, id)
	}

	if status, _ := e.doJSON(t, "GET", "/barista/queue?point_id="+pointA, baristaAccess, nil); status != http.StatusForbidden {
		t.Fatalf("queue на основную точку вне смены: ждём 403, получили %d", status)
	}
	if status, resp := e.doJSON(t, "GET", "/barista/queue?point_id="+pointB, baristaAccess, nil); status != http.StatusOK {
		t.Fatalf("queue на точку смены: %d %v", status, resp)
	}

	// Заказ на открытую точку создаётся.
	status, resp = e.doJSON(t, "POST", "/orders", clientAccess, map[string]any{
		"point_id": pointB,
		"items":    []map[string]any{{"menu_item_id": menuB, "qty": 1}},
	})
	if status != http.StatusCreated {
		t.Fatalf("заказ на точку со сменой: %d %v", status, resp)
	}

	// Как только у владельца появился график, все его точки живут по графику:
	// основная точка без смены сегодня закрыта.
	status, resp = e.doJSON(t, "GET", "/points", clientAccess, nil)
	if status != http.StatusOK {
		t.Fatalf("points после смены: %d %v", status, resp)
	}
	for _, raw := range resp["points"].([]any) {
		p := raw.(map[string]any)
		if p["id"] == pointA && p["load"].(map[string]any)["is_open"] != false {
			t.Fatal("основная точка без смены сегодня должна быть закрыта, когда график включён")
		}
	}
}

// Новый бариста создаётся без фиксированной точки: доступ появляется только
// после смены в графике.
func TestBaristaWithoutPointE2E(t *testing.T) {
	e := newTestEnv(t)
	e.srv = httptest.NewServer(e.handler)
	t.Cleanup(e.srv.Close)
	ctx := context.Background()

	var ownerID string
	if err := e.pool.QueryRow(ctx,
		`INSERT INTO users (email, role, password_hash)
		 VALUES ($1, 'owner', $2) RETURNING id`,
		uniqueEmail(), "$argon2id$v=19$m=65536,t=3,p=4$AAAAAAAAAAAAAAAAAAAAAA$AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA",
	).Scan(&ownerID); err != nil {
		t.Fatalf("seed owner: %v", err)
	}
	ownerAccess, err := auth.IssueAccessToken(e.cfg, ownerID, "owner", "owner-nopoint@test.coffeely")
	if err != nil {
		t.Fatalf("owner token: %v", err)
	}
	pointID, _ := seedOwnedPoint(t, e, ownerID, "Точка для смены")

	bEmail := uniqueEmail()
	status, resp := e.doJSON(t, "POST", "/admin/baristas", ownerAccess, map[string]string{
		"email": bEmail, "password": "supersecret2",
	})
	if status != http.StatusCreated {
		t.Fatalf("create barista without point: %d %v", status, resp)
	}
	if pid, _ := resp["point_id"].(string); pid != "" {
		t.Fatalf("у нового баристы не должно быть фиксированной точки: %v", resp)
	}
	baristaID := resp["id"].(string)

	status, resp = e.doJSON(t, "POST", "/auth/login", "", map[string]string{"email": bEmail, "password": "supersecret2"})
	if status != http.StatusOK {
		t.Fatalf("login barista: %d %v", status, resp)
	}
	baristaAccess, _ := tokensFrom(t, resp)

	status, resp = e.doJSON(t, "GET", "/barista/points", baristaAccess, nil)
	if status != http.StatusOK || len(resp["points"].([]any)) != 0 {
		t.Fatalf("без смен точек быть не должно: %d %v", status, resp)
	}
	status, resp = e.doJSON(t, "GET", "/barista/queue", baristaAccess, nil)
	if status != http.StatusConflict || resp["code"] != "no_shift" {
		t.Fatalf("queue без смены: ждём 409 no_shift, получили %d %v", status, resp)
	}

	moscow, _ := time.LoadLocation("Europe/Moscow")
	today := time.Now().In(moscow).Format("2006-01-02")
	status, resp = e.doJSON(t, "POST", "/admin/baristas/"+baristaID+"/shifts", ownerAccess, map[string]string{
		"point_id": pointID, "work_date": today, "starts_at": "00:00", "ends_at": "24:00",
	})
	if status != http.StatusCreated {
		t.Fatalf("create shift: %d %v", status, resp)
	}

	status, resp = e.doJSON(t, "GET", "/barista/points", baristaAccess, nil)
	if status != http.StatusOK || len(resp["points"].([]any)) != 1 {
		t.Fatalf("после смены должна появиться точка: %d %v", status, resp)
	}
	status, resp = e.doJSON(t, "GET", "/barista/queue?point_id="+pointID, baristaAccess, nil)
	if status != http.StatusOK {
		t.Fatalf("queue после смены: %d %v", status, resp)
	}
}

// У конца смены заказ не помещается до закрытия: это не «перегружена»,
// а отдельная ошибка point_closing с честным текстом.
func TestPointClosingE2E(t *testing.T) {
	e := newTestEnv(t)
	e.srv = httptest.NewServer(e.handler)
	t.Cleanup(e.srv.Close)
	ctx := context.Background()

	moscow, _ := time.LoadLocation("Europe/Moscow")
	now := time.Now().In(moscow)
	end := now.Add(2 * time.Minute)
	if end.Format("2006-01-02") != now.Format("2006-01-02") {
		t.Skip("у границы суток смена через полночь не поддерживается")
	}

	var ownerID string
	if err := e.pool.QueryRow(ctx,
		`INSERT INTO users (email, role, password_hash)
		 VALUES ($1, 'owner', $2) RETURNING id`,
		uniqueEmail(), "$argon2id$v=19$m=65536,t=3,p=4$AAAAAAAAAAAAAAAAAAAAAA$AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA",
	).Scan(&ownerID); err != nil {
		t.Fatalf("seed owner: %v", err)
	}
	ownerAccess, err := auth.IssueAccessToken(e.cfg, ownerID, "owner", "owner-closing@test.coffeely")
	if err != nil {
		t.Fatalf("owner token: %v", err)
	}
	pointID, menuID := seedOwnedPoint(t, e, ownerID, "Точка перед закрытием")

	var baristaID string
	if err := e.pool.QueryRow(ctx,
		`INSERT INTO users (email, role, password_hash, owner_id)
		 VALUES ($1, 'barista', $2, $3) RETURNING id`,
		uniqueEmail(), "$argon2id$v=19$m=65536,t=3,p=4$AAAAAAAAAAAAAAAAAAAAAA$AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA", ownerID,
	).Scan(&baristaID); err != nil {
		t.Fatalf("seed barista: %v", err)
	}

	today := now.Format("2006-01-02")
	status, resp := e.doJSON(t, "POST", "/admin/baristas/"+baristaID+"/shifts", ownerAccess, map[string]string{
		"point_id": pointID, "work_date": today, "starts_at": "00:00", "ends_at": end.Format("15:04"),
	})
	if status != http.StatusCreated {
		t.Fatalf("create closing shift: %d %v", status, resp)
	}

	status, resp = e.doJSON(t, "POST", "/auth/register", "", map[string]string{"email": uniqueEmail(), "password": "supersecret1"})
	if status != http.StatusCreated {
		t.Fatalf("register client: %d", status)
	}
	clientAccess, _ := tokensFrom(t, resp)

	status, resp = e.doJSON(t, "POST", "/orders", clientAccess, map[string]any{
		"point_id": pointID,
		"items":    []map[string]any{{"menu_item_id": menuID, "qty": 1}},
	})
	if status != http.StatusConflict || resp["code"] != "point_closing" {
		t.Fatalf("заказ перед закрытием: ждём 409 point_closing, получили %d %v", status, resp)
	}
}

// Готовый заказ после окна выдачи утилизируется без причины; гость видит
// статус «утилизирован», архив KDS его содержит.
func TestUtilizedOrderE2E(t *testing.T) {
	e := newTestEnv(t)
	e.srv = httptest.NewServer(e.handler)
	t.Cleanup(e.srv.Close)

	pointID, menuA, _, baristaAccess, clientAccess := seedKDS(t, e)
	order := makeOrder(t, e, clientAccess, pointID, menuA, "")
	orderID := order["id"].(string)

	for _, next := range []string{"in_production", "ready"} {
		status, resp := e.doJSON(t, "POST", "/barista/orders/"+orderID+"/status", baristaAccess, map[string]string{"status": next})
		if status != http.StatusOK {
			t.Fatalf("переход %s: %d %v", next, status, resp)
		}
	}

	// Раньше окна выдачи сервер утилизировать не даёт.
	status, resp := e.doJSON(t, "POST", "/barista/orders/"+orderID+"/status", baristaAccess, map[string]string{"status": "utilized"})
	if status != http.StatusConflict || resp["code"] != "utilize_too_early" {
		t.Fatalf("ранняя утилизация: ждём 409 utilize_too_early, получили %d %v", status, resp)
	}

	// Сдвигаем готовность на 11 минут назад — окно истекло.
	if _, err := e.pool.Exec(context.Background(),
		`UPDATE orders SET ready_at = now() - interval '11 minutes' WHERE id = $1`, orderID,
	); err != nil {
		t.Fatalf("move ready_at: %v", err)
	}

	status, resp = e.doJSON(t, "POST", "/barista/orders/"+orderID+"/status", baristaAccess, map[string]string{"status": "utilized"})
	if status != http.StatusOK {
		t.Fatalf("утилизация: %d %v", status, resp)
	}
	if resp["status"] != "utilized" {
		t.Fatalf("утилизация: статус %v", resp)
	}
	if reason, ok := resp["cancel_reason"]; ok && reason != "" {
		t.Fatalf("утилизация не должна писаться как отмена: %v", resp)
	}

	status, resp = e.doJSON(t, "GET", "/orders/"+orderID, clientAccess, nil)
	if status != http.StatusOK || resp["status"] != "utilized" {
		t.Fatalf("гость не видит утилизацию: %d %v", status, resp)
	}

	status, resp = e.doJSON(t, "GET", "/barista/queue", baristaAccess, nil)
	if status != http.StatusOK {
		t.Fatalf("queue: %d %v", status, resp)
	}
	found := false
	for _, raw := range resp["orders"].([]any) {
		entry := raw.(map[string]any)
		if entry["id"] == orderID && entry["status"] == "utilized" {
			found = true
		}
	}
	if !found {
		t.Fatal("утилизированный заказ не попал в архив KDS")
	}

	// Ошибочное нажатие откатывается: утилизирован → готов.
	status, resp = e.doJSON(t, "POST", "/barista/orders/"+orderID+"/status", baristaAccess, map[string]string{"status": "ready"})
	if status != http.StatusOK || resp["status"] != "ready" {
		t.Fatalf("возврат утилизированного: %d %v", status, resp)
	}
}
