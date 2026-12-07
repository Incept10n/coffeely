package orders

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// Bus — realtime поверх нескольких реплик. Hub живёт в памяти пода, поэтому
// событие, опубликованное на реплике A, не видел никто на реплике B (запрос
// смены статуса и WebSocket-подписка приходят на разные поды). Лечится
// дешёвым способом: каждое событие публикуется локально и одновременно уходит
// в Postgres NOTIFY, а каждая реплика слушает канал и раздаёт чужие события
// своим подписчикам.
//
// origin в сообщении — идентификатор пода: своё же событие, пришедшее из
// NOTIFY, отбрасывается (локально оно уже разослано), иначе клиенты получали
// бы дубли.
type Bus struct {
	hub    *Hub
	pool   *pgxpool.Pool
	origin string
}

// pgChannel — имя канала LISTEN/NOTIFY. Одно на приложение: в payload лежит
// логический канал (точка или пользователь).
const pgChannel = "coffeely_events"

// notifyMaxPayload — предел payload у NOTIFY (8000 байт вместе с именем
// канала). Заказ с аддонами в него обычно влезает, но не гарантированно,
// поэтому крупным событиям шлём «сходи и перечитай», а не режем JSON.
const notifyMaxPayload = 7000

// NewBus создаёт шину поверх готового Hub (он же обслуживает подписки WS).
func NewBus(pool *pgxpool.Pool) *Bus {
	return &Bus{hub: NewHub(), pool: pool, origin: newOrigin()}
}

// Hub — локальный хаб подписок (WS-соединения этого пода).
func (b *Bus) Hub() *Hub { return b.hub }

// Subscribe — подписка WS-клиента (делегируется локальному хабу).
func (b *Bus) Subscribe(channel string) (<-chan []byte, func()) {
	return b.hub.Subscribe(channel)
}

// Publish рассылает событие подписчикам этого пода и всем остальным репликам.
func (b *Bus) Publish(ctx context.Context, channel string, event any) {
	raw := jsonRaw(event)
	b.hub.publishRaw(channel, raw)
	b.notify(ctx, channel, raw)
}

func (b *Bus) notify(ctx context.Context, channel string, raw []byte) {
	if b.pool == nil {
		return
	}
	payload := struct {
		Origin string          `json:"origin"`
		Ch     string          `json:"ch"`
		Data   json.RawMessage `json:"data,omitempty"`
		Hint   bool            `json:"hint,omitempty"`
	}{Origin: b.origin, Ch: channel}

	if len(raw) <= notifyMaxPayload {
		payload.Data = json.RawMessage(raw)
	} else {
		payload.Hint = true
	}
	body, err := json.Marshal(payload)
	if err != nil {
		slog.Error("realtime: marshal notify", "err", err)
		return
	}
	// Отдельный контекст: публикация не должна зависеть от того, жив ли ещё
	// HTTP-запрос (ответ уже мог уйти клиенту).
	notifyCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	if _, err := b.pool.Exec(notifyCtx, `SELECT pg_notify($1, $2)`, pgChannel, string(body)); err != nil {
		slog.Warn("realtime: pg_notify", "err", err)
	}
}

// Run слушает канал и раздаёт события чужих реплик. Переподключается после
// обрыва (рестарт Postgres, обрыв сети) с паузой; отменяется контекстом.
func (b *Bus) Run(ctx context.Context) {
	if b.pool == nil {
		return
	}
	backoff := time.Second
	for ctx.Err() == nil {
		err := b.listen(ctx)
		if ctx.Err() != nil {
			return
		}
		slog.Warn("realtime: listen прерван, переподключаюсь", "err", err, "pause", backoff)
		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
		}
		if backoff < 30*time.Second {
			backoff *= 2
		}
	}
}

func (b *Bus) listen(ctx context.Context) error {
	// Соединение LISTEN занимается из пула на всё время жизни — пул это
	// допускает: одно из соединений просто не возвращается.
	conn, err := b.pool.Acquire(ctx)
	if err != nil {
		return err
	}
	defer conn.Release()

	if _, err := conn.Exec(ctx, "LISTEN "+pgChannel); err != nil {
		return err
	}
	for {
		n, err := conn.Conn().WaitForNotification(ctx)
		if err != nil {
			return err
		}
		if n.Channel != pgChannel {
			continue
		}
		var payload struct {
			Origin string          `json:"origin"`
			Ch     string          `json:"ch"`
			Data   json.RawMessage `json:"data"`
			Hint   bool            `json:"hint"`
		}
		if err := json.Unmarshal([]byte(n.Payload), &payload); err != nil {
			slog.Warn("realtime: notify payload", "err", err)
			continue
		}
		if payload.Origin == b.origin || payload.Ch == "" {
			continue
		}
		if payload.Hint || len(payload.Data) == 0 {
			// Слишком крупное событие: клиенту достаточно знать, что пора
			// перечитать состояние (и клиент, и KDS это умеют).
			b.hub.publishRaw(payload.Ch, jsonRaw(map[string]any{"type": "refresh"}))
			continue
		}
		b.hub.Publish(payload.Ch, payload.Data)
	}
}

func newOrigin() string {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		// Идентификатор пода нужен только для отбрасывания своих событий:
		// время-соль тоже подойдёт.
		return hex.EncodeToString([]byte(time.Now().Format(time.RFC3339Nano)))
	}
	return hex.EncodeToString(b[:])
}
