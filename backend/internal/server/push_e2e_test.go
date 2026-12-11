package server

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/Incept10n/coffeely/backend/internal/push"
)

// fakeSender — провайдер-заглушка: запоминает, что и кому ушло. Сети нет.
type fakeSender struct {
	mu   sync.Mutex
	sent []sentBatch
	// dead — токены, которые провайдер считает мёртвыми (эмуляция удалённого
	// приложения): после отправки сервис обязан их отозвать.
	dead []string
	fail error
}

type sentBatch struct {
	tokens []string
	msg    push.Message
}

func (f *fakeSender) Provider() string { return push.ProviderFCM }

func (f *fakeSender) Send(_ context.Context, tokens []string, msg push.Message) ([]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fail != nil {
		return nil, f.fail
	}
	f.sent = append(f.sent, sentBatch{tokens: append([]string{}, tokens...), msg: msg})
	return f.dead, nil
}

func (f *fakeSender) batches() []sentBatch {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]sentBatch{}, f.sent...)
}

// newPushEnv — окружение с подставным провайдером уведомлений.
func newPushEnv(t *testing.T) (*testEnv, *fakeSender) {
	t.Helper()
	e := newTestEnv(t)
	fake := &fakeSender{}
	app := NewAppWithSenders(e.pool, e.cfg, nil, []push.Sender{fake})
	e.app = app
	e.handler = app.Handler
	e.srv = httptest.NewServer(e.handler)
	t.Cleanup(e.srv.Close)
	return e, fake
}

const (
	clientDevice  = "client-device-token-0123456789"
	baristaDevice = "barista-device-token-9876543210"
)

func registerDevice(t *testing.T, e *testEnv, access, token string) {
	t.Helper()
	status, resp := e.doJSON(t, "POST", "/devices", access, map[string]string{
		"token": token, "provider": "fcm", "platform": "android",
		"app_version": "61", "device_model": "Pixel",
	})
	if status != http.StatusNoContent {
		t.Fatalf("регистрация устройства: %d: %v", status, resp)
	}
}

func drain(t *testing.T, e *testEnv) {
	t.Helper()
	if e.app == nil {
		t.Fatal("в окружении нет push-сервиса")
	}
	e.app.Push.Drain(context.Background())
}

// Тест: устройство регистрируется токеном, бариста получает пуш о новом
// заказе, гость — «готов», вышедший из аккаунта устройства пушей не получает.
func TestPushE2E(t *testing.T) {
	e, fake := newPushEnv(t)

	pointID, menuA, menuB, baristaAccess, clientAccess := seedKDS(t, e)
	registerDevice(t, e, baristaAccess, baristaDevice)
	registerDevice(t, e, clientAccess, clientDevice)

	// 1. Новый заказ → баристе (он на смене/привязан к точке).
	order := makeOrder(t, e, clientAccess, pointID, menuA, menuB)
	orderID, _ := order["id"].(string)
	drain(t, e)

	batches := fake.batches()
	if len(batches) != 1 {
		t.Fatalf("ждали 1 отправку баристе, получили %d", len(batches))
	}
	if len(batches[0].tokens) != 1 || batches[0].tokens[0] != baristaDevice {
		t.Fatalf("пуш о новом заказе ушёл не баристе: %v", batches[0].tokens)
	}
	if !strings.Contains(batches[0].msg.Title, "Новый заказ") {
		t.Fatalf("заголовок нового заказа: %q", batches[0].msg.Title)
	}
	if batches[0].msg.Data["number"] == "" {
		t.Fatalf("data.number пустой: %v", batches[0].msg.Data)
	}
	if _, leaked := batches[0].msg.Data["order_id"]; leaked {
		t.Fatalf("внутренний order_id утёк в data: %v", batches[0].msg.Data)
	}

	// 2. «В работе» → пушей нет (гостю рано, баристе незачем).
	if status, _ := e.doJSON(t, "POST", "/barista/orders/"+orderID+"/status", baristaAccess,
		map[string]string{"status": "in_production"}); status != http.StatusOK {
		t.Fatalf("in_production: %d", status)
	}
	drain(t, e)
	if got := len(fake.batches()); got != 1 {
		t.Fatalf("после in_production пушей быть не должно, всего %d", got)
	}

	// 3. «Готов» → гостю.
	if status, _ := e.doJSON(t, "POST", "/barista/orders/"+orderID+"/status", baristaAccess,
		map[string]string{"status": "ready"}); status != http.StatusOK {
		t.Fatalf("ready: %d", status)
	}
	drain(t, e)
	batches = fake.batches()
	if len(batches) != 2 {
		t.Fatalf("ждали пуш о готовности, всего отправок %d", len(batches))
	}
	ready := batches[1]
	if len(ready.tokens) != 1 || ready.tokens[0] != clientDevice {
		t.Fatalf("«готов» ушёл не гостю: %v", ready.tokens)
	}
	if !strings.Contains(ready.msg.Title, "готов") || ready.msg.Data["status"] != "ready" {
		t.Fatalf("пуш о готовности: %+v / %v", ready.msg, ready.msg.Data)
	}

	// 3b. Бариста вернул заказ в работу и снова отметил готовым: гость должен
	// получить второй пуш, даже если с прошлого прошло меньше 5 минут.
	for _, next := range []string{"in_production", "ready"} {
		if status, _ := e.doJSON(t, "POST", "/barista/orders/"+orderID+"/status", baristaAccess,
			map[string]string{"status": next}); status != http.StatusOK {
			t.Fatalf("повторный %s: %d", next, status)
		}
	}
	drain(t, e)
	batches = fake.batches()
	if len(batches) != 3 {
		t.Fatalf("ждали второй пуш о готовности, всего отправок %d", len(batches))
	}
	if again := batches[2]; len(again.tokens) != 1 || again.tokens[0] != clientDevice ||
		!strings.Contains(again.msg.Title, "готов") {
		t.Fatalf("повторный «готов» ушёл не гостю: %+v", again)
	}

	// 4. Выход из аккаунта: токен отозван, пушей больше нет.
	status, _ := e.doJSON(t, "DELETE", "/devices/"+clientDevice, clientAccess, nil)
	if status != http.StatusNoContent {
		t.Fatalf("отзыв устройства: %d", status)
	}
	var revoked bool
	if err := e.pool.QueryRow(context.Background(),
		`SELECT revoked_at IS NOT NULL FROM device_tokens WHERE token = $1`, clientDevice,
	).Scan(&revoked); err != nil {
		t.Fatalf("чтение токена: %v", err)
	}
	if !revoked {
		t.Fatal("токен не отозван")
	}

	second := makeOrder(t, e, clientAccess, pointID, menuA, "")
	secondID, _ := second["id"].(string)
	if status, _ := e.doJSON(t, "POST", "/barista/orders/"+secondID+"/status", baristaAccess,
		map[string]string{"status": "in_production"}); status != http.StatusOK {
		t.Fatalf("второй заказ in_production: %d", status)
	}
	if status, _ := e.doJSON(t, "POST", "/barista/orders/"+secondID+"/status", baristaAccess,
		map[string]string{"status": "ready"}); status != http.StatusOK {
		t.Fatalf("второй заказ ready: %d", status)
	}
	drain(t, e)
	for _, b := range fake.batches()[3:] {
		for _, tok := range b.tokens {
			if tok == clientDevice {
				t.Fatal("пуш ушёл на отозванный токен")
			}
		}
	}

	// 5. Очередь чиста: всё либо отправлено, либо помечено отказом.
	var pending int
	if err := e.pool.QueryRow(context.Background(),
		`SELECT count(*) FROM push_outbox WHERE sent_at IS NULL AND failed_at IS NULL`,
	).Scan(&pending); err != nil {
		t.Fatalf("чтение очереди: %v", err)
	}
	if pending != 0 {
		t.Fatalf("в очереди осталось %d необработанных заданий", pending)
	}
}

// Тест: провайдер признал токен мёртвым — устройство отзывается автоматически,
// ошибка отправки не валит смену статуса.
func TestPushDeadTokenRevokedE2E(t *testing.T) {
	e, fake := newPushEnv(t)
	pointID, menuA, menuB, baristaAccess, clientAccess := seedKDS(t, e)
	registerDevice(t, e, clientAccess, clientDevice)

	order := makeOrder(t, e, clientAccess, pointID, menuA, menuB)
	orderID, _ := order["id"].(string)
	if status, _ := e.doJSON(t, "POST", "/barista/orders/"+orderID+"/status", baristaAccess,
		map[string]string{"status": "in_production"}); status != http.StatusOK {
		t.Fatalf("in_production: %d", status)
	}
	if status, _ := e.doJSON(t, "POST", "/barista/orders/"+orderID+"/status", baristaAccess,
		map[string]string{"status": "ready"}); status != http.StatusOK {
		t.Fatalf("ready: %d", status)
	}

	fake.mu.Lock()
	fake.dead = []string{clientDevice}
	fake.mu.Unlock()
	drain(t, e)

	var revoked bool
	if err := e.pool.QueryRow(context.Background(),
		`SELECT revoked_at IS NOT NULL FROM device_tokens WHERE token = $1`, clientDevice,
	).Scan(&revoked); err != nil {
		t.Fatalf("чтение токена: %v", err)
	}
	if !revoked {
		t.Fatal("мёртвый токен не отозван")
	}
}

// Тест: сбой провайдера не теряет задание — оно остаётся в очереди с попыткой
// и паузой до повтора. Смена статуса при этом успешна.
func TestPushRetryOnProviderFailureE2E(t *testing.T) {
	e, fake := newPushEnv(t)
	pointID, menuA, menuB, baristaAccess, clientAccess := seedKDS(t, e)
	registerDevice(t, e, clientAccess, clientDevice)

	order := makeOrder(t, e, clientAccess, pointID, menuA, menuB)
	orderID, _ := order["id"].(string)
	if status, _ := e.doJSON(t, "POST", "/barista/orders/"+orderID+"/status", baristaAccess,
		map[string]string{"status": "in_production"}); status != http.StatusOK {
		t.Fatalf("in_production: %d", status)
	}
	fake.mu.Lock()
	fake.fail = errors.New("fcm недоступен")
	fake.mu.Unlock()
	if status, _ := e.doJSON(t, "POST", "/barista/orders/"+orderID+"/status", baristaAccess,
		map[string]string{"status": "ready"}); status != http.StatusOK {
		t.Fatalf("ready: %d", status)
	}
	drain(t, e)

	var attempts int
	var errText string
	var sent bool
	if err := e.pool.QueryRow(context.Background(), `
		SELECT attempts, last_error, sent_at IS NOT NULL FROM push_outbox
		WHERE kind = 'order_ready'`, // один заказ — одно задание гостю
	).Scan(&attempts, &errText, &sent); err != nil {
		t.Fatalf("чтение очереди: %v", err)
	}
	if sent || attempts != 1 || errText == "" {
		t.Fatalf("после сбоя: sent=%v attempts=%d err=%q", sent, attempts, errText)
	}

	// Провайдер ожил — повтор доставляет.
	fake.mu.Lock()
	fake.fail = nil
	fake.mu.Unlock()
	if _, err := e.pool.Exec(context.Background(),
		`UPDATE push_outbox SET next_at = now() WHERE kind = 'order_ready'`); err != nil {
		t.Fatalf("сброс паузы: %v", err)
	}
	drain(t, e)
	if err := e.pool.QueryRow(context.Background(),
		`SELECT sent_at IS NOT NULL FROM push_outbox WHERE kind = 'order_ready'`,
	).Scan(&sent); err != nil {
		t.Fatalf("чтение очереди: %v", err)
	}
	if !sent {
		t.Fatal("повторная отправка не выполнена")
	}
}
