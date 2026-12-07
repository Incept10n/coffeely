package orders

import (
	"context"

	"github.com/jackc/pgx/v5"
)

// Event — изменение заказа, о котором нужно рассказать наружу (push, аудит).
// Kind совпадает со статусом, в который перешёл заказ, плюс "created" для
// создания: так получателю не нужно знать детали графа переходов.
type Event struct {
	Kind    string
	Order   Order
	ActorID string
	Prev    string
	// Items — сколько всего единиц в заказе (для текста «2 позиции»).
	Items int
}

// EventHook вызывается внутри транзакции изменения заказа, до коммита: запись
// в outbox уведомлений живёт или падает вместе с заказом. Ошибка хука не
// откатывает заказ — уведомление не важнее денег и продукта; хук логирует сам.
type EventHook func(ctx context.Context, tx pgx.Tx, ev Event)

// SetEventHook подключает обработчик событий (push). Повторный вызов заменяет.
func (s *Store) SetEventHook(hook EventHook) { s.hook = hook }

// fire — безопасный вызов хука: nil-хук допустим (тесты, dev без push).
func (s *Store) fire(ctx context.Context, tx pgx.Tx, ev Event) {
	if s.hook != nil {
		s.hook(ctx, tx, ev)
	}
}
