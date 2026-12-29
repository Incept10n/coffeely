package server

// E2E-тесты аутентификации (веха M2). Требуют запущенного Postgres:
// используется отдельная тестовая БД (coffeely_test), схема пересоздаётся с нуля.
// Без доступной БД тесты скипаются (go test ./... работает и без docker).

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/golang-migrate/migrate/v4"
	_ "github.com/golang-migrate/migrate/v4/database/postgres"
	_ "github.com/golang-migrate/migrate/v4/source/file"
	"github.com/jackc/pgx/v5/pgxpool"
	_ "github.com/jackc/pgx/v5/stdlib"
	_ "github.com/lib/pq"

	"github.com/Incept10n/coffeely/backend/internal/auth"
	"github.com/Incept10n/coffeely/backend/internal/config"
)

const (
	testDSN   = "postgres://coffeely:coffeely@localhost:5432/coffeely_test?sslmode=disable"
	adminDSN  = "postgres://coffeely:coffeely@localhost:5432/postgres?sslmode=disable"
	mockEmail = "yandex.user@example.com"
)

// middayTimezone — таймзона, в которой сейчас около полудня. Тесты точек с
// рабочими часами не должны зависеть от времени прогона: за несколько минут
// до полуночи окно выдачи не помещается в рабочий день, и создание заказа
// корректно возвращает 409 point_closing. Часы точки задаются в её timezone,
// поэтому тест переводит точку в «полуденную» зону.
func middayTimezone() string {
	offset := (12 - time.Now().UTC().Hour() + 24) % 24
	if offset > 12 {
		offset -= 24
	}
	switch {
	case offset == 0:
		return "UTC"
	case offset > 0:
		return fmt.Sprintf("Etc/GMT-%d", offset)
	default:
		return fmt.Sprintf("Etc/GMT+%d", -offset)
	}
}

// useMiddayTimezone переводит точку в таймзону полудня и возвращает её.
func useMiddayTimezone(t *testing.T, e *testEnv, pointID string) *time.Location {
	t.Helper()
	tz := middayTimezone()
	if _, err := e.pool.Exec(context.Background(),
		`UPDATE points SET timezone = $1 WHERE id = $2`, tz, pointID,
	); err != nil {
		t.Fatalf("timezone точки %s: %v", pointID, err)
	}
	loc, err := time.LoadLocation(tz)
	if err != nil {
		t.Fatalf("LoadLocation(%s): %v", tz, err)
	}
	return loc
}

type testEnv struct {
	pool *pgxpool.Pool
	// app — сервер с фоновыми петлями; заполняется тестами, которым нужен
	// доступ к очереди push (New() петель не запускает).
	app     *App
	handler http.Handler
	cfg     config.Config
	mock    *httptest.Server
	srv     *httptest.Server
}

func newTestEnv(t *testing.T) *testEnv {
	t.Helper()
	ctx := context.Background()

	// Доступность БД: без неё — скип (CI/локально без docker).
	admin, err := sql.Open("postgres", adminDSN)
	if err != nil {
		t.Skipf("тестовая БД недоступна: %v", err)
	}
	if err := admin.PingContext(ctx); err != nil {
		admin.Close()
		t.Skipf("тестовая БД недоступна: %v", err)
	}
	// Пересоздаём тестовую БД с нуля: чистая схема гарантированно.
	if _, err := admin.ExecContext(ctx, "DROP DATABASE IF EXISTS coffeely_test WITH (FORCE)"); err != nil {
		admin.Close()
		t.Fatalf("drop тестовой БД: %v", err)
	}
	if _, err := admin.ExecContext(ctx, "CREATE DATABASE coffeely_test"); err != nil {
		admin.Close()
		t.Fatalf("создание тестовой БД: %v", err)
	}
	admin.Close()

	m, err := migrate.New("file://../../migrations", testDSN)
	if err != nil {
		t.Fatalf("migrate init: %v", err)
	}
	if err := m.Up(); err != nil {
		t.Fatalf("migrate up: %v", err)
	}
	defer func() {
		srcErr, dbErr := m.Close()
		if srcErr != nil || dbErr != nil {
			t.Logf("migrate close: %v %v", srcErr, dbErr)
		}
	}()

	pool, err := pgxpool.New(ctx, testDSN)
	if err != nil {
		t.Fatalf("pgxpool: %v", err)
	}
	t.Cleanup(pool.Close)

	// Mock Yandex ID (OIDC) — URLs из конфига смотрят на него.
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/token":
			_, _ = w.Write([]byte(`{"access_token":"mock-yandex-token"}`))
		case "/info":
			// Токен «чужого» приложения: client_id не наш → сервер обязан отказать.
			clientID := "test-client-id"
			if r.Header.Get("Authorization") == "OAuth foreign-token" {
				clientID = "other-client-id"
			}
			_ = json.NewEncoder(w).Encode(map[string]string{
				"id":            "ya-user-1",
				"default_email": mockEmail,
				"client_id":     clientID,
			})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(mock.Close)

	cfg := config.Config{
		Port:               "0",
		DatabaseURL:        testDSN,
		JWTSecret:          fmt.Sprintf("test-secret-%d", time.Now().UnixNano()),
		AccessTokenTTL:     15 * time.Minute,
		RefreshTokenTTL:    30 * 24 * time.Hour,
		YandexClientID:     "test-client-id",
		YandexClientSecret: "test-client-secret",
		YandexRedirectURL:  "http://localhost:8080/auth/yandex/callback",
		YandexAuthURL:      mock.URL + "/authorize",
		YandexTokenURL:     mock.URL + "/token",
		YandexInfoURL:      mock.URL + "/info",
		AdminCRMSecret:     "test-admin-secret",
		OwnerSiteURL:       "https://owner.test.invalid",
		OwnerInviteTTL:     72 * time.Hour,
	}

	return &testEnv{
		pool:    pool,
		handler: New(pool, cfg),
		cfg:     cfg,
		mock:    mock,
	}
}

// doJSON выполняет запрос против тестового сервера; body может быть nil.
func (e *testEnv) doJSON(t *testing.T, method, path, bearer string, body any) (int, map[string]any) {
	t.Helper()
	var reader *strings.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("marshal body: %v", err)
		}
		reader = strings.NewReader(string(raw))
	} else {
		reader = strings.NewReader("")
	}
	req, err := http.NewRequest(method, e.srv.URL+path, reader)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	resp, err := e.srv.Client().Do(req)
	if err != nil {
		t.Fatalf("do request: %v", err)
	}
	defer resp.Body.Close()

	var out map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&out)
	return resp.StatusCode, out
}

func tokensFrom(t *testing.T, resp map[string]any) (access, refresh string) {
	t.Helper()
	toks, ok := resp["tokens"].(map[string]any)
	if !ok {
		t.Fatalf("нет tokens в ответе: %v", resp)
	}
	return toks["access_token"].(string), toks["refresh_token"].(string)
}

func uniqueEmail() string {
	return fmt.Sprintf("user-%d@test.coffeely", time.Now().UnixNano())
}

// ownerSession — готовый активный владелец для тестов, которым нужен кабинет:
// создаёт пользователя в обход приглашения (пароль + подтверждённый email) и
// возвращает ответ /owners/login (user + tokens). Сам онбординг по заявке и
// приглашению проверяется отдельно в onboarding_e2e_test.go.
func ownerSession(t *testing.T, e *testEnv, email string) map[string]any {
	t.Helper()
	if email == "" {
		email = uniqueEmail()
	}
	hash, err := auth.HashPassword("supersecret1")
	if err != nil {
		t.Fatalf("hash owner password: %v", err)
	}
	if _, err := e.pool.Exec(context.Background(), `
		INSERT INTO users (email, role, password_hash, email_verified_at)
		VALUES ($1, 'owner', $2, now())`, email, hash); err != nil {
		t.Fatalf("insert owner: %v", err)
	}
	status, resp := e.doJSON(t, "POST", "/owners/login", "", map[string]string{
		"email": email, "password": "supersecret1",
	})
	if status != http.StatusOK {
		t.Fatalf("owners/login: %d: %v", status, resp)
	}
	return resp
}

// createOwner — ownerSession с новым email; возвращает email и access-токен.
func createOwner(t *testing.T, e *testEnv) (email, access string) {
	t.Helper()
	email = uniqueEmail()
	resp := ownerSession(t, e, email)
	access, _ = tokensFrom(t, resp)
	return email, access
}

// Тест: регистрация → вход → me → refresh с ротацией → реакция на re-use.
func TestAuthE2E(t *testing.T) {
	e := newTestEnv(t)
	e.srv = httptest.NewServer(e.handler)
	t.Cleanup(e.srv.Close)

	email := uniqueEmail()

	// register
	status, resp := e.doJSON(t, "POST", "/auth/register", "", map[string]string{"email": email, "password": "supersecret1"})
	if status != http.StatusCreated {
		t.Fatalf("register: статус %d: %v", status, resp)
	}
	access, refresh := tokensFrom(t, resp)
	if user, _ := resp["user"].(map[string]any); user["role"] != "client" {
		t.Fatalf("register: роль не client: %v", resp["user"])
	}

	// дубликат email
	if status, _ := e.doJSON(t, "POST", "/auth/register", "", map[string]string{"email": email, "password": "supersecret1"}); status != http.StatusConflict {
		t.Fatalf("register duplicate: ждём 409, получили %d", status)
	}

	// неверный пароль
	if status, _ := e.doJSON(t, "POST", "/auth/login", "", map[string]string{"email": email, "password": "wrong-password"}); status != http.StatusUnauthorized {
		t.Fatalf("login wrong password: ждём 401, получили %d", status)
	}

	// верный вход
	status, resp = e.doJSON(t, "POST", "/auth/login", "", map[string]string{"email": email, "password": "supersecret1"})
	if status != http.StatusOK {
		t.Fatalf("login: статус %d: %v", status, resp)
	}
	access2, _ := tokensFrom(t, resp)
	if access2 == access {
		t.Fatal("login выдал тот же access-токен")
	}

	// /auth/me
	status, resp = e.doJSON(t, "GET", "/auth/me", access2, nil)
	if status != http.StatusOK {
		t.Fatalf("me: статус %d: %v", status, resp)
	}
	if resp["email"] != email {
		t.Fatalf("me: чужой email: %v", resp)
	}

	// /auth/me без токена и с мусором
	if status, _ := e.doJSON(t, "GET", "/auth/me", "", nil); status != http.StatusUnauthorized {
		t.Fatalf("me без токена: ждём 401, получили %d", status)
	}
	if status, _ := e.doJSON(t, "GET", "/auth/me", "garbage.token.here", nil); status != http.StatusUnauthorized {
		t.Fatalf("me с мусорным токеном: ждём 401, получили %d", status)
	}

	// refresh: ротация
	status, resp = e.doJSON(t, "POST", "/auth/refresh", "", map[string]string{"refresh_token": refresh})
	if status != http.StatusOK {
		t.Fatalf("refresh: статус %d: %v", status, resp)
	}
	access3, refresh3 := tokensFrom(t, resp)
	if refresh3 == refresh || access3 == access2 {
		t.Fatal("refresh не ротировал токены")
	}

	// re-use старого refresh → 401 и отзыв всей сессии
	if status, _ := e.doJSON(t, "POST", "/auth/refresh", "", map[string]string{"refresh_token": refresh}); status != http.StatusUnauthorized {
		t.Fatalf("refresh re-use: ждём 401, получили %d", status)
	}
	// новый refresh тоже сожжён
	if status, _ := e.doJSON(t, "POST", "/auth/refresh", "", map[string]string{"refresh_token": refresh3}); status != http.StatusUnauthorized {
		t.Fatalf("refresh после re-use: ждём 401, получили %d", status)
	}
}

// Тест: флоу Yandex ID против mock-OIDC.
func TestYandexE2E(t *testing.T) {
	e := newTestEnv(t)
	e.srv = httptest.NewServer(e.handler)
	t.Cleanup(e.srv.Close)

	// start → редирект на mock с одноразовым state (не следуем за редиректом)
	noRedirect := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	resp, err := noRedirect.Get(e.srv.URL + "/auth/yandex/start")
	if err != nil {
		t.Fatalf("yandex start: %v", err)
	}
	location, err := url.Parse(resp.Header.Get("Location"))
	resp.Body.Close()
	if err != nil || location.Host == "" {
		t.Fatalf("yandex start: нет Location: %q, %v", resp.Header.Get("Location"), err)
	}
	if !strings.HasPrefix(location.String(), e.mock.URL) {
		t.Fatalf("yandex start: редирект не на mock: %s", location.String())
	}
	state := location.Query().Get("state")
	if state == "" {
		t.Fatal("yandex start: нет state")
	}

	// callback → пользователь создан, токены выданы
	status, body := e.doJSON(t, "GET", "/auth/yandex/callback?code=mock-code&state="+state+"&format=json", "", nil)
	if status != http.StatusOK {
		t.Fatalf("yandex callback: статус %d: %v", status, body)
	}
	if user, _ := body["user"].(map[string]any); user["email"] != mockEmail {
		t.Fatalf("yandex callback: email не совпал: %v", body["user"])
	}
	_, _ = tokensFrom(t, body)

	// state одноразовый: повторный callback отклоняется
	status, _ = e.doJSON(t, "GET", "/auth/yandex/callback?code=mock-code&state="+state+"&format=json", "", nil)
	if status != http.StatusUnauthorized {
		t.Fatalf("yandex state re-use: ждём 401, получили %d", status)
	}

	// повторный вход тем же yandex_id → тот же пользователь
	resp2, err := noRedirect.Get(e.srv.URL + "/auth/yandex/start")
	if err != nil {
		t.Fatalf("yandex start 2: %v", err)
	}
	loc2, _ := url.Parse(resp2.Header.Get("Location"))
	resp2.Body.Close()
	status, body2 := e.doJSON(t, "GET", "/auth/yandex/callback?code=mock-code&state="+loc2.Query().Get("state")+"&format=json", "", nil)
	if status != http.StatusOK {
		t.Fatalf("yandex callback 2: статус %d: %v", status, body2)
	}
	if id1, id2 := body["user"].(map[string]any)["id"], body2["user"].(map[string]any)["id"]; id1 != id2 {
		t.Fatalf("yandex: создан второй пользователь вместо входа: %v vs %v", id1, id2)
	}
}

// Тест: вход через LoginSDK (мобильное приложение). Приложение приносит
// OAuth-токен, сервер проверяет его через login.yandex.ru/info и выдаёт свою сессию.
func TestYandexSdkE2E(t *testing.T) {
	e := newTestEnv(t)
	e.srv = httptest.NewServer(e.handler)
	t.Cleanup(e.srv.Close)
	ctx := context.Background()

	// провайдер включён — приложение покажет кнопку «Войти с Яндексом»
	status, body := e.doJSON(t, "GET", "/auth/providers", "", nil)
	if status != http.StatusOK || body["yandex"] != true {
		t.Fatalf("providers: %d %v", status, body)
	}

	// пустой токен
	if status, _ := e.doJSON(t, "POST", "/auth/yandex/token", "", map[string]string{"token": "  "}); status != http.StatusBadRequest {
		t.Fatalf("пустой токен: ждём 400, получили %d", status)
	}

	// токен, выданный другому приложению (client_id не совпал)
	if status, _ := e.doJSON(t, "POST", "/auth/yandex/token", "", map[string]string{"token": "foreign-token"}); status != http.StatusUnauthorized {
		t.Fatalf("чужой client_id: ждём 401, получили %d", status)
	}

	// успешный вход: клиент создан, токены рабочие
	status, body = e.doJSON(t, "POST", "/auth/yandex/token", "", map[string]string{"token": "mock-sdk-token"})
	if status != http.StatusOK {
		t.Fatalf("yandex token: статус %d: %v", status, body)
	}
	user, _ := body["user"].(map[string]any)
	if user["email"] != mockEmail || user["role"] != "client" {
		t.Fatalf("yandex token: неверный пользователь: %v", body["user"])
	}
	firstID, _ := user["id"].(string)
	access, _ := tokensFrom(t, body)
	if status, _ := e.doJSON(t, "GET", "/auth/me", access, nil); status != http.StatusOK {
		t.Fatalf("me после входа через Яндекс: ждём 200, получили %d", status)
	}

	// повторный вход тем же yandex_id → та же учётка
	status, body = e.doJSON(t, "POST", "/auth/yandex/token", "", map[string]string{"token": "mock-sdk-token"})
	if status != http.StatusOK {
		t.Fatalf("yandex token 2: статус %d: %v", status, body)
	}
	second, _ := body["user"].(map[string]any)
	if id, _ := second["id"].(string); id != firstID {
		t.Fatalf("yandex: создан второй пользователь вместо входа: %v vs %v", firstID, id)
	}

	// Яндекс — только для клиентов. Роль проверяется и по yandex_id: клиент мог
	// быть связан раньше и потом стать баристой/владельцем.
	for _, tc := range []struct {
		role, code string
	}{
		{"barista", "yandex_barista"},
		{"owner", "yandex_owner"},
	} {
		if _, err := e.pool.Exec(ctx, `UPDATE users SET role = $2::user_role WHERE id = $1`, firstID, tc.role); err != nil {
			t.Fatalf("update role %s: %v", tc.role, err)
		}
		status, body := e.doJSON(t, "POST", "/auth/yandex/token", "", map[string]string{"token": "mock-sdk-token"})
		if status != http.StatusConflict {
			t.Fatalf("%s через Яндекс: ждём 409, получили %d (%v)", tc.role, status, body)
		}
		if body["code"] != tc.code {
			t.Fatalf("%s через Яндекс: код ошибки %v, ждём %s", tc.role, body["code"], tc.code)
		}
	}
}

// Тест: без YANDEX_CLIENT_ID вход через Яндекс выключен, приложение прячет кнопку.
func TestYandexDisabledE2E(t *testing.T) {
	e := newTestEnv(t)
	cfg := e.cfg
	cfg.YandexClientID = ""
	e.srv = httptest.NewServer(New(e.pool, cfg))
	t.Cleanup(e.srv.Close)

	status, body := e.doJSON(t, "GET", "/auth/providers", "", nil)
	if status != http.StatusOK || body["yandex"] != false {
		t.Fatalf("providers без ClientID: %d %v", status, body)
	}
	if status, _ := e.doJSON(t, "POST", "/auth/yandex/token", "", map[string]string{"token": "mock-sdk-token"}); status != http.StatusServiceUnavailable {
		t.Fatalf("токен без ClientID: ждём 503, получили %d", status)
	}
}

// Тест: бариста назначается флагом в БД (invite-коды упразднены вместе с ролью
// owner): роль подхватывается при refresh (читается из БД), KDS-очередь доступна.
func TestBaristaFlagE2E(t *testing.T) {
	e := newTestEnv(t)
	e.srv = httptest.NewServer(e.handler)
	t.Cleanup(e.srv.Close)
	ctx := context.Background()

	// точка для привязки баристы
	var pointID string
	if err := e.pool.QueryRow(ctx,
		`INSERT INTO points (title, address, verification_status) VALUES ('Точка тест', 'ул. Тестовая 1', 'approved') RETURNING id`,
	).Scan(&pointID); err != nil {
		t.Fatalf("seed point: %v", err)
	}

	// клиент регистрируется
	email := uniqueEmail()
	status, resp := e.doJSON(t, "POST", "/auth/register", "", map[string]string{"email": email, "password": "supersecret1"})
	if status != http.StatusCreated {
		t.Fatalf("register: статус %d", status)
	}
	clientAccess, clientRefresh := tokensFrom(t, resp)

	// до флага очередь недоступна
	status, _ = e.doJSON(t, "GET", "/barista/queue", clientAccess, nil)
	if status != http.StatusForbidden {
		t.Fatalf("queue клиентом: ждём 403, получили %d", status)
	}

	// флаг в БД: роль + привязка к точке (то, что раньше делал claim-invite)
	if _, err := e.pool.Exec(ctx,
		`UPDATE users SET role = 'barista' WHERE email = $1`, email,
	); err != nil {
		t.Fatalf("flag barista: %v", err)
	}
	if _, err := e.pool.Exec(ctx,
		`INSERT INTO barista_points (user_id, point_id)
		 SELECT u.id, $2 FROM users u WHERE u.email = $1`, email, pointID,
	); err != nil {
		t.Fatalf("bind point: %v", err)
	}

	// роль обновляется после refresh (роль читается из БД)
	status, resp = e.doJSON(t, "POST", "/auth/refresh", "", map[string]string{"refresh_token": clientRefresh})
	if status != http.StatusOK {
		t.Fatalf("refresh после флага: статус %d: %v", status, resp)
	}
	baristaAccess, _ := tokensFrom(t, resp)
	status, resp = e.doJSON(t, "GET", "/auth/me", baristaAccess, nil)
	if status != http.StatusOK || resp["role"] != "barista" {
		t.Fatalf("me после флага: статус %d, роль %v", status, resp["role"])
	}

	// очередь доступна
	status, resp = e.doJSON(t, "GET", "/barista/queue", baristaAccess, nil)
	if status != http.StatusOK {
		t.Fatalf("queue бариста: статус %d: %v", status, resp)
	}
}

// Тест: кабинет владельца на сайте. Владелец создан суперадмином (здесь —
// сразу активный); вход в приложение ему запрещён (роль owner живёт только
// на сайте); в кабинете создаёт точку с меню и рабочего баристу, который
// затем входит в приложение и видит очередь.
func TestOwnerAdminE2E(t *testing.T) {
	e := newTestEnv(t)
	e.srv = httptest.NewServer(e.handler)
	t.Cleanup(e.srv.Close)

	// владелец уже создан по заявке
	email := uniqueEmail()
	resp := ownerSession(t, e, email)
	if role, _ := resp["user"].(map[string]any)["role"].(string); role != "owner" {
		t.Fatalf("owners/login: роль %v", resp["user"])
	}
	ownerAccess, _ := tokensFrom(t, resp)

	// вход владельца в приложение запрещён
	status, _ := e.doJSON(t, "POST", "/auth/login", "", map[string]string{"email": email, "password": "supersecret1"})
	if status != http.StatusForbidden {
		t.Fatalf("auth/login владельцем: ждём 403, получили %d", status)
	}
	// вход владельца в кабинет — ок
	status, _ = e.doJSON(t, "POST", "/owners/login", "", map[string]string{"email": email, "password": "supersecret1"})
	if status != http.StatusOK {
		t.Fatalf("owners/login: статус %d", status)
	}

	// клиент и аноним в админку не допускаются
	client := registerClient(t, e)
	status, _ = e.doJSON(t, "GET", "/admin/points", client, nil)
	if status != http.StatusForbidden {
		t.Fatalf("admin/points клиентом: ждём 403, получили %d", status)
	}
	status, _ = e.doJSON(t, "GET", "/admin/points", "", nil)
	if status != http.StatusUnauthorized {
		t.Fatalf("admin/points без токена: ждём 401, получили %d", status)
	}

	// владелец создаёт точку с меню
	status, resp = e.doJSON(t, "POST", "/admin/points", ownerAccess, map[string]any{
		"title": "Точка владельца", "address": "ул. Тестовая 1",
		"lat": 55.7558, "lng": 37.6173,
		"window_minutes": 5, "max_orders_per_window": 3,
		"work_start": "08:00", "work_end": "20:00",
		"menu": []map[string]any{{"title": "Капучино", "price_minor": 25000, "prep_seconds": 180}},
	})
	if status != http.StatusCreated {
		t.Fatalf("admin/points: статус %d: %v", status, resp)
	}
	pointID, _ := resp["id"].(string)
	if pointID == "" {
		t.Fatalf("admin/points: нет id: %v", resp)
	}
	status, resp = e.doJSON(t, "GET", "/admin/points", ownerAccess, nil)
	if status != http.StatusOK || len(resp["points"].([]any)) != 1 {
		t.Fatalf("admin/points list: %d: %v", status, resp)
	}

	// владелец создаёт баристу на свою точку
	bEmail := uniqueEmail()
	status, resp = e.doJSON(t, "POST", "/admin/baristas", ownerAccess, map[string]string{"email": bEmail, "password": "supersecret2", "point_id": pointID})
	if status != http.StatusCreated {
		t.Fatalf("admin/baristas: статус %d: %v", status, resp)
	}
	baristaID, _ := resp["id"].(string)
	if baristaID == "" {
		t.Fatalf("admin/baristas: нет id: %v", resp)
	}
	// Пароль не хранится и не возвращается даже при создании.
	if _, has := resp["password"]; has {
		t.Fatalf("admin/baristas: пароль не должен возвращаться: %v", resp)
	}

	// бариста входит в приложение (разрешено) и видит очередь
	status, resp = e.doJSON(t, "POST", "/auth/login", "", map[string]string{"email": bEmail, "password": "supersecret2"})
	if status != http.StatusOK {
		t.Fatalf("auth/login бариста: статус %d: %v", status, resp)
	}
	if role, _ := resp["user"].(map[string]any)["role"].(string); role != "barista" {
		t.Fatalf("auth/login бариста: роль %v", resp["user"])
	}
	baristaAccess, _ := tokensFrom(t, resp)
	status, resp = e.doJSON(t, "GET", "/barista/queue", baristaAccess, nil)
	if status != http.StatusOK {
		t.Fatalf("queue бариста: статус %d: %v", status, resp)
	}

	// пароль баристы не хранится обратимо и не виден владельцу после создания
	status, resp = e.doJSON(t, "GET", "/admin/baristas", ownerAccess, nil)
	if status != http.StatusOK {
		t.Fatalf("admin/baristas list: %d: %v", status, resp)
	}
	bList, _ := resp["baristas"].([]any)
	if len(bList) != 1 {
		t.Fatalf("admin/baristas list: ждём 1 баристу: %v", resp)
	}
	bItem, _ := bList[0].(map[string]any)
	if _, has := bItem["password"]; has {
		t.Fatalf("admin/baristas list: пароль не должен возвращаться: %v", resp)
	}
	if _, has := bItem["password_enc"]; has {
		t.Fatalf("admin/baristas list: password_enc не должен возвращаться: %v", resp)
	}
	var encColumns int
	if err := e.pool.QueryRow(context.Background(), `
		SELECT count(*) FROM information_schema.columns
		WHERE table_name = 'users' AND column_name = 'password_enc'`).Scan(&encColumns); err != nil {
		t.Fatalf("схема users: %v", err)
	}
	if encColumns != 0 {
		t.Fatal("users.password_enc должна быть удалена: обратимое хранение паролей запрещено")
	}

	// владелец редактирует аккаунт баристы: email, пароль и точка
	newEmail := uniqueEmail()
	status, resp = e.doJSON(t, "PATCH", "/admin/baristas/"+baristaID, ownerAccess, map[string]any{
		"email": newEmail, "password": "newsecret55", "point_id": pointID,
	})
	if status != http.StatusOK {
		t.Fatalf("admin/baristas patch: %d: %v", status, resp)
	}
	if resp["email"] != newEmail {
		t.Fatalf("admin/baristas patch: не применилось: %v", resp)
	}
	if _, has := resp["password"]; has {
		t.Fatalf("admin/baristas patch: пароль не должен возвращаться: %v", resp)
	}
	status, _ = e.doJSON(t, "POST", "/auth/login", "", map[string]string{"email": bEmail, "password": "supersecret2"})
	if status != http.StatusUnauthorized {
		t.Fatalf("старый пароль после смены: ждём 401, получили %d", status)
	}
	status, resp = e.doJSON(t, "POST", "/auth/login", "", map[string]string{"email": newEmail, "password": "newsecret55"})
	if status != http.StatusOK {
		t.Fatalf("вход с новым паролем: %d: %v", status, resp)
	}

	// владелец меняет информацию о точке
	status, resp = e.doJSON(t, "PATCH", "/admin/points/"+pointID, ownerAccess, map[string]any{
		"title": "Точка переименована", "address": "ул. Новая 2", "is_active": true,
		"window_minutes": 10, "max_orders_per_window": 5,
		"work_start": "09:00", "work_end": "21:00",
	})
	if status != http.StatusOK {
		t.Fatalf("admin/points patch: %d: %v", status, resp)
	}
	if resp["title"] != "Точка переименована" || resp["address"] != "ул. Новая 2" {
		t.Fatalf("admin/points patch: не применилось: %v", resp)
	}
	capacity, _ := resp["capacity_config"].(map[string]any)
	if capacity["window_minutes"] != float64(10) || capacity["max_orders_per_window"] != float64(5) ||
		capacity["work_start"] != "09:00" || capacity["work_end"] != "21:00" {
		t.Fatalf("admin/points patch: ёмкость не применилась: %v", capacity)
	}

	// владелец видит и правит товары точки
	status, resp = e.doJSON(t, "GET", "/admin/points/"+pointID+"/menu", ownerAccess, nil)
	if status != http.StatusOK {
		t.Fatalf("admin menu: %d: %v", status, resp)
	}
	menu, _ := resp["items"].([]any)
	if len(menu) != 1 {
		t.Fatalf("admin menu: ждём 1 позицию: %v", resp)
	}
	itemID, _ := menu[0].(map[string]any)["id"].(string)
	status, resp = e.doJSON(t, "PATCH", "/admin/menu/"+itemID, ownerAccess, map[string]any{
		"title": "Флэт уайт", "price_minor": 30000, "prep_seconds": 200,
	})
	if status != http.StatusOK || resp["title"] != "Флэт уайт" || resp["price_minor"] != float64(30000) {
		t.Fatalf("admin menu patch: %d: %v", status, resp)
	}
	status, resp = e.doJSON(t, "POST", "/admin/points/"+pointID+"/menu", ownerAccess, map[string]any{
		"title": "Американо", "price_minor": 15000, "prep_seconds": 90,
	})
	if status != http.StatusCreated {
		t.Fatalf("admin menu create: %d: %v", status, resp)
	}
	newItemID, _ := resp["id"].(string)
	status, resp = e.doJSON(t, "PATCH", "/admin/menu/"+newItemID, ownerAccess, map[string]any{"is_available": false})
	if status != http.StatusOK || resp["is_available"] != false {
		t.Fatalf("admin menu hide: %d: %v", status, resp)
	}
	status, resp = e.doJSON(t, "GET", "/admin/points/"+pointID+"/menu", ownerAccess, nil)
	if status != http.StatusOK {
		t.Fatalf("admin menu после правок: %d: %v", status, resp)
	}
	if menu, _ = resp["items"].([]any); len(menu) != 2 {
		t.Fatalf("admin menu после правок: ждём 2 позиции: %v", resp)
	}

	// другой владелец не может привязать баристу к чужой точке
	_, owner2 := createOwner(t, e)
	status, _ = e.doJSON(t, "POST", "/admin/baristas", owner2, map[string]string{"email": uniqueEmail(), "password": "supersecret4", "point_id": pointID})
	if status != http.StatusForbidden {
		t.Fatalf("чужая точка: ждём 403, получили %d", status)
	}
	status, _ = e.doJSON(t, "PATCH", "/admin/points/"+pointID, owner2, map[string]any{"title": "чужая"})
	if status != http.StatusNotFound {
		t.Fatalf("чужая точка patch: ждём 404, получили %d", status)
	}
	status, _ = e.doJSON(t, "PATCH", "/admin/menu/"+itemID, owner2, map[string]any{"title": "чужое"})
	if status != http.StatusNotFound {
		t.Fatalf("чужое меню patch: ждём 404, получили %d", status)
	}
	status, _ = e.doJSON(t, "PATCH", "/admin/baristas/"+baristaID, owner2, map[string]any{"password": "supersecret6"})
	if status != http.StatusNotFound {
		t.Fatalf("чужой бариста patch: ждём 404, получили %d", status)
	}
}
