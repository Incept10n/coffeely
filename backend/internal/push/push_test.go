package push

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestRender(t *testing.T) {
	slot := time.Date(2026, 12, 7, 12, 15, 0, 0, time.FixedZone("MSK", 3*3600))
	p := Payload{
		OrderID: "o-1", Number: "K7M2", PointTitle: "Coffee Point", Timezone: "Europe/Moscow",
		SlotStart: slot, Items: 3, CancelReason: "закончилось молоко",
	}

	cases := []struct {
		kind      string
		titleWant string
		bodyWant  string
	}{
		{KindNewOrder, "Новый заказ №K7M2", "3 позиции · к 12:15"},
		{KindOrderReady, "Заказ №K7M2 готов", "Coffee Point · Заберите в течение 10 минут"},
		{KindCancelled, "Заказ №K7M2 отменён", "Нажмите, чтобы посмотреть причину"},
		{KindGuestCancel, "Заказ №K7M2 отменён гостем", "Coffee Point · уберите из работы"},
		{KindUtilized, "Заказ №K7M2 утилизирован", "Вы не забрали заказ вовремя"},
		{KindDeadline, "Заказ №K7M2 — 2 минуты", "Coffee Point · пора отдавать, окно в 12:15"},
	}
	for _, c := range cases {
		msg, ok := render(c.kind, p)
		if !ok {
			t.Fatalf("%s: события нет", c.kind)
		}
		if msg.Title != c.titleWant {
			t.Errorf("%s: заголовок %q, ждали %q", c.kind, msg.Title, c.titleWant)
		}
		if msg.Body != c.bodyWant {
			t.Errorf("%s: текст %q, ждали %q", c.kind, msg.Body, c.bodyWant)
		}
		if msg.Data["number"] != "K7M2" || msg.Data["type"] != c.kind {
			t.Errorf("%s: data неполные: %v", c.kind, msg.Data)
		}
		// Внутренний UUID в payload быть не должно: он уходит в Google.
		if v, ok := msg.Data["order_id"]; ok {
			t.Errorf("%s: order_id утёк в data: %q", c.kind, v)
		}
		if strings.Contains(msg.Tag, p.OrderID) {
			t.Errorf("%s: order_id утёк в tag: %q", c.kind, msg.Tag)
		}
		if msg.TTL <= 0 || msg.Tag == "" {
			t.Errorf("%s: пустые ttl/tag", c.kind)
		}
	}

	if _, ok := render("unknown", p); ok {
		t.Fatal("неизвестный вид должен отбрасываться")
	}

	// Пустая причина отмены — человеческий текст, а не пустое уведомление.
	if msg, _ := render(KindCancelled, Payload{Number: "K7M2"}); msg.Body == "" {
		t.Fatal("отмена без причины: пустой текст")
	}
}

func TestItemsText(t *testing.T) {
	cases := map[int]string{
		0: "", 1: "1 позиция", 2: "2 позиции", 5: "5 позиций",
		11: "11 позиций", 21: "21 позиция", 24: "24 позиции",
	}
	for n, want := range cases {
		if got := itemsText(n); got != want {
			t.Errorf("itemsText(%d)=%q, ждали %q", n, got, want)
		}
	}
}

func TestIsDeadToken(t *testing.T) {
	if !isDeadToken(404, "UNREGISTERED", "") {
		t.Error("UNREGISTERED должен считаться мёртвым токеном")
	}
	if !isDeadToken(400, "INVALID_ARGUMENT", "The registration token is not a valid FCM registration token") {
		t.Error("битый registration token — мёртвый")
	}
	if isDeadToken(400, "INVALID_ARGUMENT", "Invalid JSON payload received") {
		t.Error("битый payload — не мёртвый токен, нужен ретрай")
	}
	if isDeadToken(500, "UNAVAILABLE", "") {
		t.Error("5xx — временная ошибка")
	}
}

func TestFCMBody(t *testing.T) {
	s := &fcmSender{projectID: "p", now: time.Now}
	body := s.body("tok", Message{
		Title: "Заказ готов", Body: "Заберите", Tag: "order_412",
		Data: map[string]string{"number": "412"},
	})
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	var out struct {
		Message struct {
			Token   string            `json:"token"`
			Data    map[string]string `json:"data"`
			Android struct {
				Priority     string `json:"priority"`
				TTL          string `json:"ttl"`
				CollapseKey  string `json:"collapse_key"`
				Notification struct {
					ChannelID string `json:"channel_id"`
					Tag       string `json:"tag"`
					Icon      string `json:"icon"`
				} `json:"notification"`
			} `json:"android"`
			Notification struct {
				Title string `json:"title"`
				Body  string `json:"body"`
			} `json:"notification"`
		} `json:"message"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	m := out.Message
	if m.Token != "tok" || m.Data["number"] != "412" {
		t.Fatalf("token/data: %+v", m)
	}
	if _, ok := m.Data["order_id"]; ok {
		t.Fatalf("order_id утёк в data: %+v", m.Data)
	}
	if m.Android.Priority != "HIGH" || m.Android.TTL != "900s" {
		t.Fatalf("android: %+v", m.Android)
	}
	if m.Android.Notification.ChannelID != "orders" || m.Android.Notification.Tag != "order_412" ||
		m.Android.Notification.Icon != "ic_notification" {
		t.Fatalf("android.notification: %+v", m.Android.Notification)
	}
	if m.Notification.Title != "Заказ готов" {
		t.Fatalf("notification: %+v", m.Notification)
	}
}

// Тест: обмен JWT сервисного аккаунта на access_token и отправка сообщения.
// Сеть не нужна: FCM-эндпоинты подменены httptest-сервером.
func TestFCMAuthAndSend(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	keyPEM := pem.EncodeToMemory(&pem.Block{
		Type:  "PRIVATE KEY",
		Bytes: mustPKCS8(t, key),
	})
	dir := t.TempDir()
	credFile := filepath.Join(dir, "sa.json")
	sa := map[string]string{
		"project_id": "coffeely-test", "client_email": "push@coffeely-test.iam.gserviceaccount.com",
		"private_key": string(keyPEM), "token_uri": "",
	}
	raw, _ := json.Marshal(sa)
	if err := os.WriteFile(credFile, raw, 0o600); err != nil {
		t.Fatal(err)
	}

	var gotToken string
	var gotMessage map[string]any
	fcm := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/token"):
			if err := r.ParseForm(); err != nil {
				t.Errorf("form: %v", err)
			}
			assertion := r.PostForm.Get("assertion")
			if strings.Count(assertion, ".") != 2 {
				t.Errorf("assertion не JWT: %q", assertion)
			}
			_, _ = w.Write([]byte(`{"access_token":"ya29.test","expires_in":3600}`))
		case strings.HasSuffix(r.URL.Path, "/messages:send"):
			gotToken = strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
			_ = json.NewDecoder(r.Body).Decode(&gotMessage)
			_, _ = w.Write([]byte(`{"name":"projects/x/messages/1"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer fcm.Close()

	sender, err := NewFCM("", credFile)
	if err != nil {
		t.Fatalf("NewFCM: %v", err)
	}
	s := sender.(*fcmSender)
	s.tokenURI = fcm.URL + "/token"
	s.endpoint = fcm.URL + "/messages:send"
	s.client = fcm.Client()

	dead, err := s.Send(context.Background(), []string{"tok-1"}, Message{Title: "t", Body: "b", Tag: "order_1"})
	if err != nil {
		t.Fatalf("Send: %v", err)
	}
	if len(dead) != 0 {
		t.Fatalf("мёртвые токены: %v", dead)
	}
	if gotToken != "ya29.test" {
		t.Fatalf("access_token не передан: %q", gotToken)
	}
	if gotMessage["message"] == nil {
		t.Fatalf("пустое сообщение: %v", gotMessage)
	}
}

func TestFCMDeadToken(t *testing.T) {
	key, _ := rsa.GenerateKey(rand.Reader, 2048)
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: mustPKCS8(t, key)})
	credFile := filepath.Join(t.TempDir(), "sa.json")
	raw, _ := json.Marshal(map[string]string{
		"project_id": "p", "client_email": "e@x", "private_key": string(keyPEM),
	})
	if err := os.WriteFile(credFile, raw, 0o600); err != nil {
		t.Fatal(err)
	}

	fcm := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/token") {
			_, _ = w.Write([]byte(`{"access_token":"a","expires_in":3600}`))
			return
		}
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"error":{"code":404,"status":"NOT_FOUND","details":[{"errorCode":"UNREGISTERED"}]}}`))
	}))
	defer fcm.Close()

	sender, err := NewFCM("", credFile)
	if err != nil {
		t.Fatal(err)
	}
	s := sender.(*fcmSender)
	s.tokenURI = fcm.URL + "/token"
	s.endpoint = fcm.URL + "/messages:send"
	s.client = fcm.Client()

	dead, err := s.Send(context.Background(), []string{"gone"}, Message{Title: "t", Tag: "order_1"})
	if err != nil {
		t.Fatalf("мёртвый токен не должен давать ошибку ретрая: %v", err)
	}
	if len(dead) != 1 || dead[0] != "gone" {
		t.Fatalf("мёртвый токен не помечен: %v", dead)
	}
}

func TestNewFCMBadCredentials(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "bad.json")
	_ = os.WriteFile(file, []byte(`{"project_id":"p"}`), 0o600)
	if _, err := NewFCM("", file); err == nil {
		t.Fatal("без private_key должен быть отказ")
	}
	if _, err := NewFCM("", filepath.Join(dir, "missing.json")); err == nil {
		t.Fatal("отсутствующий файл должен быть ошибкой")
	}
}

func TestNormalizeProvider(t *testing.T) {
	cases := map[string]string{
		"": "fcm", "FCM": "fcm", "fcm ": "fcm", "rustore": "rustore",
		"RUSTORE": "rustore", "apns": "apns", "ios": "apns", "что-то": "fcm",
	}
	for in, want := range cases {
		if got := normalizeProvider(in); got != want {
			t.Errorf("normalizeProvider(%q)=%q, ждали %q", in, got, want)
		}
	}
}

func mustPKCS8(t *testing.T, key *rsa.PrivateKey) []byte {
	t.Helper()
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	return der
}

// Payload из outbox до миграции 000020 хранил номер числом. Такой разбор
// должен работать: иначе задания, поставленные перед деплоем, потеряются.
func TestPayloadNumberUnmarshal(t *testing.T) {
	cases := map[string]string{
		`{"number":"K7M2"}`: "K7M2",
		`{"number":412}`:    "412",
		`{"number":null}`:   "",
		`{}`:                "",
	}
	for raw, want := range cases {
		var p Payload
		if err := json.Unmarshal([]byte(raw), &p); err != nil {
			t.Fatalf("%s: %v", raw, err)
		}
		if string(p.Number) != want {
			t.Errorf("%s: номер %q, ждали %q", raw, p.Number, want)
		}
	}
}
