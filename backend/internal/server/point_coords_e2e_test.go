package server

// E2E: координаты точки для карты (веха M10) вместе с модерацией адреса
// (M12). Точку создаёт владелец в кабинете, но гости видят её только после
// подтверждения во внутренней админке. Правка адреса/координат возвращает
// точку на проверку.

import (
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// doAdminRequest — запрос к внутренней админке с секретом из конфига теста.
func doAdminRequest(t *testing.T, e *testEnv, method, path string, body any) (int, map[string]any) {
	t.Helper()
	raw := ""
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("marshal body: %v", err)
		}
		raw = string(data)
	}
	req, err := http.NewRequest(method, e.srv.URL+path, strings.NewReader(raw))
	if err != nil {
		t.Fatalf("new admin request: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Admin-Secret", e.cfg.AdminCRMSecret)
	resp, err := e.srv.Client().Do(req)
	if err != nil {
		t.Fatalf("do admin request: %v", err)
	}
	defer resp.Body.Close()
	var out map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&out)
	return resp.StatusCode, out
}

func findPoint(pointsAny any, id string) (map[string]any, bool) {
	points, ok := pointsAny.([]any)
	if !ok {
		return nil, false
	}
	for _, raw := range points {
		p, ok := raw.(map[string]any)
		if ok && p["id"] == id {
			return p, true
		}
	}
	return nil, false
}

func near(a, b float64) bool { return math.Abs(a-b) < 1e-9 }

func TestPointCoordsE2E(t *testing.T) {
	e := newTestEnv(t)
	e.srv = httptest.NewServer(e.handler)
	t.Cleanup(e.srv.Close)

	// Владелец на сайте.
	status, resp := e.doJSON(t, "POST", "/owners/register", "",
		map[string]string{"email": uniqueEmail(), "password": "supersecret1"})
	if status != http.StatusCreated {
		t.Fatalf("owners/register: %d: %v", status, resp)
	}
	ownerAccess, _ := tokensFrom(t, resp)

	// Точка с координатами: создана, но пока не подтверждена.
	status, resp = e.doJSON(t, "POST", "/admin/points", ownerAccess, map[string]any{
		"title": "Точка на карте", "address": "ул. Ленина, 1",
		"lat": 55.7558, "lng": 37.6173,
		"work_start": "08:00", "work_end": "20:00",
	})
	if status != http.StatusCreated {
		t.Fatalf("создание точки: %d: %v", status, resp)
	}
	pointID, _ := resp["id"].(string)
	if pointID == "" {
		t.Fatalf("нет id: %v", resp)
	}
	if resp["verification_status"] != "pending" {
		t.Fatalf("новая точка должна быть pending: %v", resp["verification_status"])
	}
	if lat, _ := resp["lat"].(float64); !near(lat, 55.7558) {
		t.Fatalf("lat в ответе создания: %v", resp["lat"])
	}

	// Владелец видит координаты и статус в кабинете.
	status, resp = e.doJSON(t, "GET", "/admin/points", ownerAccess, nil)
	if status != http.StatusOK {
		t.Fatalf("admin/points: %d: %v", status, resp)
	}
	owned, ok := findPoint(resp["points"], pointID)
	if !ok {
		t.Fatalf("точка не видна владельцу: %v", resp)
	}
	if lat, _ := owned["lat"].(float64); !near(lat, 55.7558) {
		t.Fatalf("lat в кабинете: %v", owned["lat"])
	}

	// Гость НЕ видит точку до подтверждения.
	client := registerClient(t, e)
	status, resp = e.doJSON(t, "GET", "/points", client, nil)
	if status != http.StatusOK {
		t.Fatalf("points: %d: %v", status, resp)
	}
	if _, ok := findPoint(resp["points"], pointID); ok {
		t.Fatal("pending-точка не должна быть видна гостю")
	}

	// Заявка попала в очередь модерации.
	status, resp = doAdminRequest(t, e, "GET", "/internal/admin/points/pending", nil)
	if status != http.StatusOK {
		t.Fatalf("pending points: %d: %v", status, resp)
	}
	queue, _ := resp["points"].([]any)
	if len(queue) != 1 || queue[0].(map[string]any)["id"] != pointID {
		t.Fatalf("очередь модерации: %v", resp)
	}
	if addr := queue[0].(map[string]any)["address"]; addr != "ул. Ленина, 1" {
		t.Fatalf("адрес в заявке: %v", addr)
	}

	// Подтверждаем — точка появляется у гостя с координатами. Второй гейт:
	// без оплаты или триала точка всё равно скрыта, поэтому запускаем триал.
	status, resp = doAdminRequest(t, e, "POST", "/internal/admin/points/"+pointID+"/verify",
		map[string]any{"decision": "approve"})
	if status != http.StatusOK {
		t.Fatalf("approve: %d: %v", status, resp)
	}
	status, resp = e.doJSON(t, "POST", "/admin/points/"+pointID+"/trial", ownerAccess, nil)
	if status != http.StatusOK {
		t.Fatalf("trial: %d: %v", status, resp)
	}
	status, resp = e.doJSON(t, "GET", "/points", client, nil)
	if status != http.StatusOK {
		t.Fatalf("points после approve: %d", status)
	}
	visible, ok := findPoint(resp["points"], pointID)
	if !ok {
		t.Fatalf("approved-точка обязана быть видна гостю")
	}
	if lat, _ := visible["lat"].(float64); !near(lat, 55.7558) {
		t.Fatalf("lat у гостя: %v", visible["lat"])
	}
	if lng, _ := visible["lng"].(float64); !near(lng, 37.6173) {
		t.Fatalf("lng у гостя: %v", visible["lng"])
	}

	// Владелец двигает пин — точка снова на проверке и скрыта от гостя.
	status, resp = e.doJSON(t, "PATCH", "/admin/points/"+pointID, ownerAccess,
		map[string]any{"lat": 59.9343, "lng": 30.3351})
	if status != http.StatusOK {
		t.Fatalf("PATCH координат: %d: %v", status, resp)
	}
	if resp["verification_status"] != "pending" {
		t.Fatalf("PATCH координат должен вернуть pending: %v", resp["verification_status"])
	}
	status, resp = e.doJSON(t, "GET", "/points", client, nil)
	if status != http.StatusOK {
		t.Fatalf("points после PATCH: %d", status)
	}
	if _, ok := findPoint(resp["points"], pointID); ok {
		t.Fatal("после правки пина точка не должна быть видна гостю")
	}

	// Без пина точку создать нельзя — нечего проверять.
	status, _ = e.doJSON(t, "POST", "/admin/points", ownerAccess, map[string]any{
		"title": "Точка без карты", "address": "ул. Без Координат, 2",
		"work_start": "08:00", "work_end": "20:00",
	})
	if status != http.StatusBadRequest {
		t.Fatalf("точка без координат: ждём 400, получили %d", status)
	}

	// Без адреса — тоже нельзя.
	status, _ = e.doJSON(t, "POST", "/admin/points", ownerAccess, map[string]any{
		"title": "Точка без адреса", "lat": 55.0, "lng": 37.0,
		"work_start": "08:00", "work_end": "20:00",
	})
	if status != http.StatusBadRequest {
		t.Fatalf("точка без адреса: ждём 400, получили %d", status)
	}

	// Половина пары координат — ошибка.
	status, _ = e.doJSON(t, "POST", "/admin/points", ownerAccess, map[string]any{
		"title": "Только широта", "address": "ул. Одна, 1", "lat": 55.0,
		"work_start": "08:00", "work_end": "20:00",
	})
	if status != http.StatusBadRequest {
		t.Fatalf("lat без lng: ждём 400, получили %d", status)
	}

	// Выход за диапазон — ошибка.
	status, _ = e.doJSON(t, "POST", "/admin/points", ownerAccess, map[string]any{
		"title": "Кривая широта", "address": "ул. Кривая, 1", "lat": 91.0, "lng": 37.0,
		"work_start": "08:00", "work_end": "20:00",
	})
	if status != http.StatusBadRequest {
		t.Fatalf("lat=91: ждём 400, получили %d", status)
	}

	// PATCH одной половины пары — тоже ошибка.
	status, _ = e.doJSON(t, "PATCH", "/admin/points/"+pointID, ownerAccess,
		map[string]any{"lng": 30.0})
	if status != http.StatusBadRequest {
		t.Fatalf("PATCH lng без lat: ждём 400, получили %d", status)
	}
}
