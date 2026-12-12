package orders

import (
	"context"
	"encoding/json"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// Тест шины между репликами: событие, опубликованное одним подом, должно
// дойти до WebSocket-подписчика другого пода. Без БД тест пропускается.
func TestBusAcrossPods(t *testing.T) {
	// Шине нужны только LISTEN/NOTIFY, схема не нужна. Поэтому по умолчанию
	// смотрим в базу postgres, а не coffeely_test: e2e-тесты пакета server
	// пересоздают coffeely_test через DROP DATABASE ... FORCE, и при
	// параллельном запуске пакетов наш LISTEN-коннект умирал вместе с БД.
	dsn := os.Getenv("COFFEELY_TEST_DSN")
	if dsn == "" {
		dsn = "postgres://coffeely:coffeely@localhost:5432/postgres?sslmode=disable"
	}
	pool, err := pgxpool.New(context.Background(), dsn)
	if err != nil {
		t.Skipf("нет тестовой БД: %v", err)
	}
	defer pool.Close()
	if err := pool.Ping(context.Background()); err != nil {
		t.Skipf("нет тестовой БД: %v", err)
	}

	// Две «реплики»: у каждой свой Hub и свой LISTEN.
	podA := NewBus(pool)
	podB := NewBus(pool)
	runCtx, stopRun := context.WithCancel(context.Background())
	defer stopRun() // до pool.Close: LISTEN-соединение должно вернуться в пул
	go podB.Run(runCtx)

	ctx := context.Background()

	channel := "user:realtime-test-" + time.Now().Format("150405.000000")
	localA, unsubA := podA.Subscribe(channel)
	defer unsubA()
	remoteB, unsubB := podB.Subscribe(channel)
	defer unsubB()

	event := map[string]any{"type": "order_status", "order": map[string]any{"id": "o-1", "status": "ready"}}

	// LISTEN на втором поде поднимается асинхронно — повторяем публикацию,
	// пока событие не доедет (в проде это доли секунды, но в тесте гонка).
	deadline := time.After(8 * time.Second)
	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()

	gotLocal, gotRemote := false, false
	for !gotLocal || !gotRemote {
		podA.Publish(ctx, channel, event)
		select {
		case <-deadline:
			t.Fatalf("событие не дошло: local=%v remote=%v", gotLocal, gotRemote)
		case raw := <-localA:
			gotLocal = true
			assertEvent(t, raw)
		case raw := <-remoteB:
			gotRemote = true
			assertEvent(t, raw)
		case <-tick.C:
		}
	}
}

func assertEvent(t *testing.T, raw []byte) {
	t.Helper()
	var out struct {
		Type  string `json:"type"`
		Order struct {
			ID     string `json:"id"`
			Status string `json:"status"`
		} `json:"order"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("событие не JSON: %v (%s)", err, raw)
	}
	if out.Type != "order_status" || out.Order.ID != "o-1" || out.Order.Status != "ready" {
		t.Fatalf("событие повреждено: %s", raw)
	}
}
