// Package orders — заказы, KDS-очередь баристы, метрики дедлайнов (M3) и
// клиентский флоу v2 (M4): клиент не выбирает окно — точка назначает его сама
// по текущей очереди и ёмкости (points.PlanSlot).
package orders

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Incept10n/coffeely/backend/internal/billing"
	"github.com/Incept10n/coffeely/backend/internal/httpx"
	"github.com/Incept10n/coffeely/backend/internal/points"
)

var (
	ErrOrderNotFound   = httpx.NewError(404, "order_not_found", "заказ не найден")
	ErrPointNotFound   = httpx.NewError(404, "point_not_found", "точка не найдена")
	ErrForbiddenOrder  = httpx.NewError(403, "forbidden_order", "нет доступа к этому заказу")
	ErrBadTransition   = httpx.NewError(409, "bad_transition", "недопустимый переход статуса")
	ErrEmptyOrder      = httpx.NewError(400, "empty_order", "заказ без позиций")
	ErrPointInactive   = httpx.NewError(409, "point_inactive", "точка неактивна")
	ErrPointUnverified = httpx.NewError(409, "point_unverified", "точка ещё проходит проверку")
	// Второй гейт: адрес проверен, но за период не заплачено и триал не идёт.
	ErrPointUnpaid      = httpx.NewError(409, "point_unpaid", "точка не оплачена — оплатите или запустите пробный период")
	ErrMenuItemNotFound = httpx.NewError(400, "menu_item_not_found", "позиция меню недоступна в этой точке")
	// Отмена — не «кнопка на всякий случай»: владелец включает её в настройках
	// кофейни, а бариста обязан объяснить причину.
	ErrCancelReasonRequired = httpx.NewError(400, "cancel_reason_required", "укажите, почему вы отменяете заказ")
	ErrCancelReasonTooLong  = httpx.NewError(400, "cancel_reason_too_long", "причина отмены слишком длинная (максимум 500 символов)")
	ErrCancelDisabled       = httpx.NewError(409, "cancel_disabled", "отмена заказов выключена в настройках кофейни")
	// Гость может передумать, пока заказ не передан в производство. После
	// «В работе» отмена — только через кофейню (иначе уже потрачены продукты).
	ErrCancelTooLate = httpx.NewError(409, "cancel_too_late", "заказ уже готовится — отменить можно только через кофейню")
	// Утилизация — не отмена: заказ приготовлен, но гость не забрал его за
	// окно выдачи. До истечения окна сервер утилизировать не даёт.
	ErrUtilizeTooEarly = httpx.NewError(409, "utilize_too_early", "окно выдачи ещё не истекло — заказ нельзя утилизировать")
	// Бариста может работать только на точке из своей смены на сегодня.
	ErrForbiddenPoint = httpx.NewError(403, "forbidden_point", "эта точка не в вашей смене")
	ErrNoShift        = httpx.NewError(409, "no_shift", "на сегодня смен нет — обратитесь к владельцу")
)

// PickupWindow — сколько готовый заказ ждёт гостя. После этого кофейня вправе
// утилизировать заказ; таймер видят и гость, и бариста.
const PickupWindow = 10 * time.Minute

// Статусы заказов (совпадают с enum в БД).
const (
	StatusCreated      = "created"
	StatusPaid         = "paid"
	StatusInProduction = "in_production"
	StatusReady        = "ready"
	StatusGivenOut     = "given_out"
	StatusCancelled    = "cancelled"
	StatusUtilized     = "utilized"
)

// allowedTransitions — граф переходов, ведут бариста (M3) и клиент (отмена в M4).
// Назад по производственной цепочке тоже можно: ошибочный тап «Готов»/«Выдан»
// не должен требовать пересоздания заказа у гостя. Отменённый заказ можно
// вернуть в работу — отмена всегда подтверждается диалогом, но промах пальцем
// случается и там. Отмена разрешена на любом активном этапе (кроме уже
// выданного заказа), но только если владелец включил её в настройках кофейни.
var allowedTransitions = map[string]map[string]bool{
	StatusPaid:         {StatusInProduction: true, StatusCancelled: true},
	StatusInProduction: {StatusReady: true, StatusPaid: true, StatusCancelled: true},
	StatusReady:        {StatusGivenOut: true, StatusInProduction: true, StatusCancelled: true, StatusUtilized: true},
	StatusGivenOut:     {StatusReady: true},
	StatusCancelled:    {StatusPaid: true},
	StatusUtilized:     {StatusReady: true},
}

// Order — заказ как он уходит в API.
type Order struct {
	ID         string    `json:"id"`
	Number     string    `json:"number"`
	PointID    string    `json:"point_id"`
	PointTitle string    `json:"point_title,omitempty"`
	ClientID   string    `json:"client_id"`
	Status     string    `json:"status"`
	SlotStart  time.Time `json:"pickup_slot_start"`
	SlotEnd    time.Time `json:"pickup_slot_end"`
	// Deadline — когда заказ должен быть готов. Клиент видит его как «готов к HH:MM».
	Deadline time.Time `json:"deadline_at"`
	// AcceptBy — к какому времени бариста должен взять заказ (ETA точки).
	AcceptBy time.Time `json:"accept_by_at"`
	// AcceptInSeconds — сколько секунд осталось до AcceptBy на момент ответа;
	// отрицательное значение — бариста уже опоздал. Считается при выдаче API.
	AcceptInSeconds int64 `json:"accept_in_seconds"`
	// CancelReason — почему бариста отменил заказ. Пусто у активных заказов.
	CancelReason string `json:"cancel_reason,omitempty"`
	// ReadyAt — когда бариста нажал «Готов»; от него идёт окно выдачи.
	ReadyAt *time.Time `json:"ready_at,omitempty"`
	// PickupDeadlineAt — до какого времени гость должен забрать готовый заказ.
	PickupDeadlineAt *time.Time `json:"pickup_deadline_at,omitempty"`
	// PickupSecondsLeft — сколько осталось до PickupDeadlineAt на момент ответа;
	// отрицательное — окно выдачи истекло, кофейня вправе утилизировать заказ.
	PickupSecondsLeft int64     `json:"pickup_seconds_left"`
	TotalMinor        int64     `json:"total_minor"`
	CreatedAt         time.Time `json:"created_at"`
	Items             []Item    `json:"items,omitempty"`
}

// Item — позиция заказа.
type Item struct {
	MenuItemID string      `json:"menu_item_id"`
	Title      string      `json:"title"`
	Qty        int         `json:"qty"`
	PriceMinor int64       `json:"price_minor"`
	Addons     []ItemAddon `json:"addons,omitempty"`
}

// ItemAddon — снимок добавки в позиции заказа (название и цена на момент заказа).
type ItemAddon struct {
	AddonID    string `json:"addon_id,omitempty"`
	Title      string `json:"title"`
	PriceMinor int64  `json:"price_minor"`
}

// CreateItem — позиция нового заказа от клиента: напиток, количество и добавки.
type CreateItem struct {
	MenuItemID string
	Qty        int
	AddonIDs   []string
}

// SlotPlanner — движок ёмкости точки (points.Store.PlanSlot).
type SlotPlanner func(ctx context.Context, tx pgx.Tx, pointID string, ownPrep time.Duration, now time.Time) (points.SlotPlan, error)

// Store — SQL для заказов.
type Store struct {
	pool *pgxpool.Pool
	// planner — движок ёмкости: назначает окно производства по очереди точки.
	planner SlotPlanner
	// hook — уведомления о событиях заказа (push); nil — не отправлять.
	hook EventHook
}

func NewStore(pool *pgxpool.Pool, planner SlotPlanner) *Store {
	return &Store{pool: pool, planner: planner}
}

// Create создаёт заказ (v1: статус paid — «оплата в кассе при получении»).
// Окно производства не приходит от клиента: его назначает движок ёмкости —
// ближайшее окно, в котором точка успеет сделать заказ после текущей очереди
// и после того, как бариста возьмёт заказ в работу.
// deadline_at = начало окна − сумма prep_seconds (когда начинать готовить).
// Гость видит начало окна как время готовности.
// accept_by_at = сейчас + ETA точки «бариста возьмёт заказ», но не позже дедлайна.
func (s *Store) Create(ctx context.Context, pointID, clientID string, items []CreateItem, now time.Time) (Order, error) {
	if len(items) == 0 {
		return Order{}, ErrEmptyOrder
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Order{}, fmt.Errorf("orders: create tx: %w", err)
	}
	defer tx.Rollback(ctx)

	// Блокируем точку: она же сериализует назначение окон.
	var pointActive bool
	var pointStatus string
	var capacityRaw []byte
	var serving bool
	if err := tx.QueryRow(ctx,
		`SELECT is_active, verification_status, capacity_config, `+billing.ServeCond("points")+`
		 FROM points WHERE id = $1 FOR UPDATE`, pointID,
	).Scan(&pointActive, &pointStatus, &capacityRaw, &serving); err != nil {
		if err == pgx.ErrNoRows {
			return Order{}, ErrPointNotFound
		}
		return Order{}, fmt.Errorf("orders: point: %w", err)
	}
	if !pointActive {
		return Order{}, ErrPointInactive
	}
	if pointStatus != "approved" {
		return Order{}, ErrPointUnverified
	}
	if !serving {
		return Order{}, ErrPointUnpaid
	}

	var ownPrep time.Duration
	var total int64
	type lineAddon struct {
		AddonID    string
		Title      string
		PriceMinor int64
		Prep       int
	}
	type line struct {
		MenuID string
		Qty    int
		Price  int64
		Addons []lineAddon
	}
	lines := make([]line, 0, len(items))
	for _, it := range items {
		if it.Qty <= 0 {
			return Order{}, ErrEmptyOrder
		}
		var prep int
		var price int64
		err := tx.QueryRow(ctx, `
			SELECT prep_seconds, price_minor FROM menu_items
			WHERE id = $1 AND point_id = $2 AND is_available`, it.MenuItemID, pointID,
		).Scan(&prep, &price)
		if err != nil {
			if err == pgx.ErrNoRows {
				return Order{}, fmt.Errorf("%w: %s", ErrMenuItemNotFound, it.MenuItemID)
			}
			return Order{}, fmt.Errorf("orders: menu item: %w", err)
		}
		total += price * int64(it.Qty)
		ownPrep += time.Duration(prep*it.Qty) * time.Second

		l := line{MenuID: it.MenuItemID, Qty: it.Qty, Price: price}
		for _, addonID := range it.AddonIDs {
			var a lineAddon
			err := tx.QueryRow(ctx, `
				SELECT id, title, price_minor, prep_seconds FROM addons
				WHERE id = $1 AND menu_item_id = $2 AND is_available`, addonID, it.MenuItemID,
			).Scan(&a.AddonID, &a.Title, &a.PriceMinor, &a.Prep)
			if err != nil {
				if err == pgx.ErrNoRows {
					return Order{}, fmt.Errorf("%w: addon %s", ErrMenuItemNotFound, addonID)
				}
				return Order{}, fmt.Errorf("orders: addon: %w", err)
			}
			total += a.PriceMinor * int64(it.Qty)
			ownPrep += time.Duration(a.Prep*it.Qty) * time.Second
			l.Addons = append(l.Addons, a)
		}
		lines = append(lines, l)
	}

	plan, err := s.planner(ctx, tx, pointID, ownPrep, now)
	if err != nil {
		return Order{}, err
	}

	// «Взять в работу» не может быть позже начала производства: иначе бариста
	// видел бы «взять к 11:38» при «готовить к 11:34». Движок уже закладывает
	// ETA в готовность; страховка нужна для старых политик и граничных конфигов.
	acceptBy := now.Add(points.AcceptETA(capacityRaw))
	if acceptBy.After(plan.Deadline) {
		acceptBy = plan.Deadline
	}

	o := Order{
		PointID: pointID, ClientID: clientID, Status: StatusPaid,
		SlotStart: plan.Start, SlotEnd: plan.End, Deadline: plan.Deadline,
		AcceptBy: acceptBy, TotalMinor: total,
	}
	// Номер случайный (LnLn), поэтому вставка идёт с ON CONFLICT: занятый номер
	// не роняет транзакцию, а просто берётся следующий. После 40 занятых
	// четырёхсимвольных попыток формат расширяется до LnLnLn, чтобы база
	// никогда не «залипла» на исчерпанном пространстве.
	for attempt := 0; attempt < 100; attempt++ {
		o.Number = newOrderNumber(2 + attempt/40)
		err = tx.QueryRow(ctx, `
			INSERT INTO orders (point_id, client_id, status, pickup_slot_start, pickup_slot_end, deadline_at, accept_by_at, total_minor, order_number)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
			ON CONFLICT (order_number) DO NOTHING
			RETURNING id, created_at`,
			pointID, clientID, StatusPaid, plan.Start, plan.End, plan.Deadline, o.AcceptBy, total, o.Number,
		).Scan(&o.ID, &o.CreatedAt)
		if err == pgx.ErrNoRows {
			continue
		}
		break
	}
	if o.ID == "" {
		return Order{}, fmt.Errorf("orders: insert: no free order number")
	}
	if err != nil {
		return Order{}, fmt.Errorf("orders: insert: %w", err)
	}

	for _, l := range lines {
		var orderItemID string
		if err := tx.QueryRow(ctx, `
			INSERT INTO order_items (order_id, menu_item_id, qty, price_minor)
			VALUES ($1, $2, $3, $4)
			RETURNING id`,
			o.ID, l.MenuID, l.Qty, l.Price,
		).Scan(&orderItemID); err != nil {
			return Order{}, fmt.Errorf("orders: insert item: %w", err)
		}
		for _, a := range l.Addons {
			if _, err := tx.Exec(ctx, `
				INSERT INTO order_item_addons (order_item_id, addon_id, title, price_minor, prep_seconds)
				VALUES ($1, $2, $3, $4, $5)`,
				orderItemID, a.AddonID, a.Title, a.PriceMinor, a.Prep,
			); err != nil {
				return Order{}, fmt.Errorf("orders: insert addon: %w", err)
			}
		}
	}

	if _, err := tx.Exec(ctx,
		`INSERT INTO order_events (order_id, event, actor_id) VALUES ($1, $2, $3)`,
		o.ID, StatusPaid, clientID,
	); err != nil {
		return Order{}, fmt.Errorf("orders: event paid: %w", err)
	}

	units := 0
	for _, l := range lines {
		units += l.Qty
	}
	// Пуш баристе — в том же коммите: если сервер умрёт после вставки заказа,
	// уведомление всё равно уедет из outbox, а не потеряется.
	s.fire(ctx, tx, Event{Kind: "created", Order: o, ActorID: clientID, Items: units})

	if err := tx.Commit(ctx); err != nil {
		return Order{}, fmt.Errorf("orders: commit: %w", err)
	}
	o.Items, err = s.items(ctx, o.ID)
	if err != nil {
		return Order{}, err
	}
	o.computeEta(time.Now())
	return o, nil
}

// ListByClient — «мои заказы»: активные сверху, затем история (последние limit).
func (s *Store) ListByClient(ctx context.Context, clientID string, limit int) ([]Order, error) {
	if limit <= 0 || limit > 100 {
		limit = 30
	}
	rows, err := s.pool.Query(ctx, `
		SELECT o.id, o.order_number, o.point_id, COALESCE(p.title, ''), o.client_id, o.status,
		       o.pickup_slot_start, o.pickup_slot_end, o.deadline_at, o.accept_by_at,
		       o.cancel_reason, o.ready_at, o.total_minor, o.created_at
		FROM orders o
		LEFT JOIN points p ON p.id = o.point_id
		WHERE o.client_id = $1
		ORDER BY (o.status IN ('paid', 'in_production', 'ready')) DESC, o.created_at DESC
		LIMIT $2`, clientID, limit)
	if err != nil {
		return nil, fmt.Errorf("orders: list by client: %w", err)
	}
	defer rows.Close()

	out := make([]Order, 0, limit)
	for rows.Next() {
		var o Order
		if err := rows.Scan(&o.ID, &o.Number, &o.PointID, &o.PointTitle, &o.ClientID, &o.Status,
			&o.SlotStart, &o.SlotEnd, &o.Deadline, &o.AcceptBy, &o.CancelReason, &o.ReadyAt,
			&o.TotalMinor, &o.CreatedAt); err != nil {
			return nil, fmt.Errorf("orders: scan: %w", err)
		}
		out = append(out, o)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	now := time.Now()
	for i := range out {
		if out[i].Items, err = s.items(ctx, out[i].ID); err != nil {
			return nil, err
		}
		out[i].computeEta(now)
	}
	return out, nil
}

// ByID возвращает заказ с позициями; для клиента — только свой.
func (s *Store) ByID(ctx context.Context, id string) (Order, error) {
	o, err := s.scanOrder(s.pool.QueryRow(ctx, `
		SELECT id, order_number, point_id, client_id, status,
		       pickup_slot_start, pickup_slot_end, deadline_at, accept_by_at,
		       cancel_reason, ready_at, total_minor, created_at
		FROM orders WHERE id = $1`, id))
	if err != nil {
		return Order{}, err
	}
	o.Items, err = s.items(ctx, o.ID)
	if err != nil {
		return Order{}, err
	}
	o.computeEta(time.Now())
	return o, nil
}

// QueueOfPoint — активные заказы точки по дедлайну (для KDS).
func (s *Store) QueueOfPoint(ctx context.Context, pointID string) ([]Order, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT id, order_number, point_id, client_id, status,
		       pickup_slot_start, pickup_slot_end, deadline_at, accept_by_at,
		       cancel_reason, ready_at, total_minor, created_at
		FROM orders
		WHERE point_id = $1 AND status IN ($2, $3, $4)
		ORDER BY deadline_at`,
		pointID, StatusPaid, StatusInProduction, StatusReady,
	)
	if err != nil {
		return nil, fmt.Errorf("orders: queue: %w", err)
	}
	defer rows.Close()

	now := time.Now()
	var out []Order
	for rows.Next() {
		o, err := s.scanOrder(rows)
		if err != nil {
			return nil, err
		}
		if o.Items, err = s.items(ctx, o.ID); err != nil {
			return nil, err
		}
		o.computeEta(now)
		out = append(out, o)
	}
	return out, rows.Err()
}

// HistoryOfPoint — выданные и отменённые заказы точки за сегодня (в таймзоне
// точки): архив дня для KDS-борды, чтобы бариста видел, что уже закрыто.
// Точка отсчёта — событие смены статуса из журнала order_events.
func (s *Store) HistoryOfPoint(ctx context.Context, pointID string, limit int) ([]Order, error) {
	if limit <= 0 || limit > 100 {
		limit = 20
	}
	rows, err := s.pool.Query(ctx, `
		SELECT o.id, o.order_number, o.point_id, o.client_id, o.status,
		       o.pickup_slot_start, o.pickup_slot_end, o.deadline_at, o.accept_by_at,
		       o.cancel_reason, o.ready_at, o.total_minor, o.created_at
		FROM orders o
		JOIN points p ON p.id = o.point_id
		WHERE o.point_id = $1
		  AND o.status IN ($2, $3, $4)
		  AND EXISTS (
		      SELECT 1 FROM order_events ev
		      WHERE ev.order_id = o.id AND ev.event = o.status::text
		        AND (ev.at AT TIME ZONE p.timezone)::date
		            = (now() AT TIME ZONE p.timezone)::date
		  )
		ORDER BY o.deadline_at DESC
		LIMIT $5`,
		pointID, StatusGivenOut, StatusCancelled, StatusUtilized, limit,
	)
	if err != nil {
		return nil, fmt.Errorf("orders: history: %w", err)
	}
	defer rows.Close()

	now := time.Now()
	out := make([]Order, 0, limit)
	for rows.Next() {
		o, err := s.scanOrder(rows)
		if err != nil {
			return nil, err
		}
		if o.Items, err = s.items(ctx, o.ID); err != nil {
			return nil, err
		}
		o.computeEta(now)
		out = append(out, o)
	}
	return out, rows.Err()
}

// CancelEnabled — включил ли владелец кофейни отмену заказов для баристы.
func (s *Store) CancelEnabled(ctx context.Context, pointID string) (bool, error) {
	var enabled bool
	err := s.pool.QueryRow(ctx, `
		SELECT COALESCE(u.cancel_enabled, false)
		FROM points p
		LEFT JOIN users u ON u.id = p.owner_id
		WHERE p.id = $1`, pointID,
	).Scan(&enabled)
	if err == pgx.ErrNoRows {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("orders: cancel enabled: %w", err)
	}
	return enabled, nil
}

// CancelByClient отменяет заказ самим гостем, пока его не перевели в
// производство. Это не «кнопка на всякий случай», а право гостя передумать:
// после начала приготовления продукты уже потрачены, поэтому отмена — через
// кофейню. Причина фиксируется в журнале и видна баристе.
func (s *Store) CancelByClient(ctx context.Context, orderID, clientID, reason string, now time.Time) (Order, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Order{}, fmt.Errorf("orders: cancel tx: %w", err)
	}
	defer tx.Rollback(ctx)

	var current, ownerID, orderPointID string
	var orderNumber string
	err = tx.QueryRow(ctx,
		`SELECT status, client_id, point_id, order_number FROM orders WHERE id = $1 FOR UPDATE`, orderID,
	).Scan(&current, &ownerID, &orderPointID, &orderNumber)
	if err == pgx.ErrNoRows {
		return Order{}, ErrOrderNotFound
	}
	if err != nil {
		return Order{}, fmt.Errorf("orders: cancel load: %w", err)
	}
	if ownerID != clientID {
		return Order{}, ErrForbiddenOrder
	}
	if current != StatusPaid && current != StatusCreated {
		return Order{}, ErrCancelTooLate
	}

	reason = strings.TrimSpace(reason)
	if len([]rune(reason)) > 500 {
		return Order{}, ErrCancelReasonTooLong
	}
	// Гость причину не обязан указывать; без неё остаётся понятная пометка,
	// по которой в админке видно, что отменил именно гость.
	if reason == "" {
		reason = "Отменён гостем"
	}
	if _, err := tx.Exec(ctx, `
		UPDATE orders
		SET status = $2::order_status, cancel_reason = $3
		WHERE id = $1`, orderID, StatusCancelled, reason,
	); err != nil {
		return Order{}, fmt.Errorf("orders: cancel update: %w", err)
	}
	if _, err := tx.Exec(ctx,
		`INSERT INTO order_events (order_id, event, at, actor_id) VALUES ($1, $2, $3, $4)`,
		orderID, StatusCancelled, now, clientID,
	); err != nil {
		return Order{}, fmt.Errorf("orders: cancel event: %w", err)
	}
	s.fire(ctx, tx, Event{
		Kind: StatusCancelled, Prev: current, ActorID: clientID,
		Order: Order{
			ID: orderID, Number: orderNumber, PointID: orderPointID,
			ClientID: clientID, Status: StatusCancelled, CancelReason: reason,
		},
	})
	if err := tx.Commit(ctx); err != nil {
		return Order{}, fmt.Errorf("orders: cancel commit: %w", err)
	}
	return s.ByID(ctx, orderID)
}

// Transition меняет статус с валидацией перехода и пишет событие. Промах
// дедлайна фиксируется в момент «Готов», а не «Выдан»: заказ, приготовленный
// вовремя и забытый гостем, — не вина баристы. Отмена требует причину и
// разрешена только если владелец включил её в настройках кофейни (исключение —
// утилизация готового заказа после окна выдачи).
func (s *Store) Transition(ctx context.Context, orderID, actorID, next, reason string, now time.Time) (Order, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Order{}, fmt.Errorf("orders: transition tx: %w", err)
	}
	defer tx.Rollback(ctx)

	var current, pointID, clientID string
	var orderNumber string
	var slotStart time.Time
	var readyAt *time.Time
	var cancelEnabled bool
	err = tx.QueryRow(ctx, `
		SELECT o.status, o.point_id, o.order_number, o.client_id, o.pickup_slot_start, o.ready_at,
		       COALESCE(u.cancel_enabled, false)
		FROM orders o
		JOIN points p ON p.id = o.point_id
		LEFT JOIN users u ON u.id = p.owner_id
		WHERE o.id = $1
		FOR UPDATE OF o`, orderID,
	).Scan(&current, &pointID, &orderNumber, &clientID, &slotStart, &readyAt, &cancelEnabled)
	if err == pgx.ErrNoRows {
		return Order{}, ErrOrderNotFound
	}
	if err != nil {
		return Order{}, fmt.Errorf("orders: load: %w", err)
	}
	if !allowedTransitions[current][next] {
		return Order{}, fmt.Errorf("%s -> %s: %w", current, next, ErrBadTransition)
	}

	reason = strings.TrimSpace(reason)
	if next == StatusCancelled {
		if reason == "" {
			return Order{}, ErrCancelReasonRequired
		}
		if len([]rune(reason)) > 500 {
			return Order{}, ErrCancelReasonTooLong
		}
		// Готовый заказ после окна выдачи можно утилизировать даже с выключенной
		// настройкой: это не «отмена по желанию», а регламент свежести.
		expired := readyAt != nil && now.After(readyAt.Add(PickupWindow))
		if !cancelEnabled && !(current == StatusReady && expired) {
			return Order{}, ErrCancelDisabled
		}
	}
	if next == StatusUtilized {
		// Утилизировать можно только готовый заказ и только после окна выдачи.
		// Причина не нужна: это системное действие, а не решение баристы.
		if current != StatusReady || readyAt == nil || !now.After(readyAt.Add(PickupWindow)) {
			return Order{}, ErrUtilizeTooEarly
		}
		reason = ""
	}

	// Откат закрывающего статуса убирает событие, по которому считаются метрики:
	// заказ, выданный по ошибке, не должен попадать в отчёты дважды, когда
	// бариста вернёт его и закроет снова.
	if current == StatusGivenOut && next == StatusReady {
		var at time.Time
		err := tx.QueryRow(ctx,
			`SELECT at FROM order_events
			 WHERE order_id = $1 AND event = 'given_out'
			 ORDER BY at DESC LIMIT 1`, orderID,
		).Scan(&at)
		if err != nil && err != pgx.ErrNoRows {
			return Order{}, fmt.Errorf("orders: given_out event: %w", err)
		}
		if err == nil {
			if _, err := tx.Exec(ctx,
				`DELETE FROM order_events WHERE order_id = $1 AND event = 'given_out' AND at = $2`,
				orderID, at,
			); err != nil {
				return Order{}, fmt.Errorf("orders: delete given_out event: %w", err)
			}
		}
	}
	// Возврат «Готов → В работе» отменяет и готовность, и возможный промах:
	// заказ снова в производстве, метрика ещё не закрыта.
	// Возврат утилизированного заказа в выдачу — исправление ошибочного
	// нажатия. Событие утилизации удаляем, чтобы заказ не закрылся дважды.
	if current == StatusUtilized && next == StatusReady {
		if _, err := tx.Exec(ctx,
			`DELETE FROM order_events WHERE order_id = $1 AND event = 'utilized'`,
			orderID,
		); err != nil {
			return Order{}, fmt.Errorf("orders: delete utilized event: %w", err)
		}
	}
	if current == StatusReady && next == StatusInProduction {
		var at time.Time
		err := tx.QueryRow(ctx,
			`SELECT at FROM order_events
			 WHERE order_id = $1 AND event = 'ready'
			 ORDER BY at DESC LIMIT 1`, orderID,
		).Scan(&at)
		if err != nil && err != pgx.ErrNoRows {
			return Order{}, fmt.Errorf("orders: ready event: %w", err)
		}
		if err == nil {
			if _, err := tx.Exec(ctx,
				`DELETE FROM order_events
				 WHERE order_id = $1 AND event IN ('ready', 'deadline_missed') AND at = $2`,
				orderID, at,
			); err != nil {
				return Order{}, fmt.Errorf("orders: delete ready event: %w", err)
			}
		}
	}
	if current == StatusCancelled && next == StatusPaid {
		if _, err := tx.Exec(ctx,
			`DELETE FROM order_events WHERE order_id = $1 AND event = 'cancelled'`,
			orderID,
		); err != nil {
			return Order{}, fmt.Errorf("orders: delete cancelled event: %w", err)
		}
	}

	if _, err := tx.Exec(ctx, `
		UPDATE orders
		SET status = $2::order_status,
		    ready_at = CASE
		        WHEN $2::text = 'ready' AND $3::text = 'given_out' THEN ready_at
		        WHEN $2::text = 'ready' THEN $4
		        WHEN $2::text = 'in_production' AND $3::text = 'ready' THEN NULL
		        ELSE ready_at END,
		    cancel_reason = CASE
		        WHEN $2::text = 'cancelled' THEN $5
		        WHEN $2::text = 'utilized' THEN ''
		        WHEN $2::text = 'paid' AND $3::text = 'cancelled' THEN ''
		        ELSE cancel_reason END
		WHERE id = $1`,
		orderID, next, current, now, reason,
	); err != nil {
		return Order{}, fmt.Errorf("orders: update status: %w", err)
	}
	if _, err := tx.Exec(ctx,
		`INSERT INTO order_events (order_id, event, at, actor_id) VALUES ($1, $2, $3, $4)`,
		orderID, next, now, actorID,
	); err != nil {
		return Order{}, fmt.Errorf("orders: insert event: %w", err)
	}

	// Промах — «не успели приготовить к началу окна выдачи». Поздний визит гостя
	// на эту метрику не влияет.
	if next == StatusReady && current == StatusInProduction && now.After(slotStart) {
		if _, err := tx.Exec(ctx,
			`INSERT INTO order_events (order_id, event, at, actor_id) VALUES ($1, 'deadline_missed', $2, $3)`,
			orderID, now, actorID,
		); err != nil {
			return Order{}, fmt.Errorf("orders: insert missed: %w", err)
		}
	}

	s.fire(ctx, tx, Event{
		Kind: next, Prev: current, ActorID: actorID,
		Order: Order{
			ID: orderID, Number: orderNumber, PointID: pointID,
			ClientID: clientID, Status: next, CancelReason: reason,
			SlotStart: slotStart, ReadyAt: readyAt,
		},
	})

	if err := tx.Commit(ctx); err != nil {
		return Order{}, fmt.Errorf("orders: commit: %w", err)
	}
	return s.ByID(ctx, orderID)
}

// Metrics — соблюдённые/промаханные дедлайны точки за день (в таймзоне точки).
// Считаем по моменту готовности: заказ вовремя приготовлен, если ready_at не
// позже начала окна выдачи. Время фактической выдачи гостю не участвует.
func (s *Store) Metrics(ctx context.Context, pointID string, day time.Time) (onTime, missed int, err error) {
	err = s.pool.QueryRow(ctx, `
		WITH outs AS (
			SELECT DISTINCT ON (o.id) o.id, o.ready_at, o.pickup_slot_start
			FROM orders o
			JOIN order_events ev ON ev.order_id = o.id AND ev.event IN ('given_out', 'utilized')
			JOIN points p ON p.id = o.point_id
			WHERE o.point_id = $1
			  AND (ev.at AT TIME ZONE p.timezone)::date = ($2::timestamptz AT TIME ZONE p.timezone)::date
			ORDER BY o.id, ev.at DESC
		)
		SELECT
			count(*) FILTER (WHERE ready_at IS NULL OR ready_at <= pickup_slot_start),
			count(*) FILTER (WHERE ready_at IS NOT NULL AND ready_at > pickup_slot_start)
		FROM outs`,
		pointID, day,
	).Scan(&onTime, &missed)
	if err != nil {
		return 0, 0, fmt.Errorf("orders: metrics: %w", err)
	}
	return onTime, missed, nil
}

func (s *Store) scanOrder(row pgx.Row) (Order, error) {
	var o Order
	err := row.Scan(&o.ID, &o.Number, &o.PointID, &o.ClientID, &o.Status,
		&o.SlotStart, &o.SlotEnd, &o.Deadline, &o.AcceptBy,
		&o.CancelReason, &o.ReadyAt, &o.TotalMinor, &o.CreatedAt)
	if err == pgx.ErrNoRows {
		return Order{}, ErrOrderNotFound
	}
	if err != nil {
		return Order{}, fmt.Errorf("orders: scan: %w", err)
	}
	return o, nil
}

// computeEta заполняет accept_in_seconds и окно выдачи относительно now и
// чинит старые заказы, где accept_by_at оказался позже дедлайна производства.
func (o *Order) computeEta(now time.Time) {
	if !o.AcceptBy.IsZero() {
		if !o.Deadline.IsZero() && o.AcceptBy.After(o.Deadline) {
			o.AcceptBy = o.Deadline
		}
		o.AcceptInSeconds = int64(o.AcceptBy.Sub(now) / time.Second)
	}
	if o.ReadyAt != nil {
		deadline := o.ReadyAt.Add(PickupWindow)
		o.PickupDeadlineAt = &deadline
		o.PickupSecondsLeft = int64(deadline.Sub(now) / time.Second)
	}
}

func (s *Store) items(ctx context.Context, orderID string) ([]Item, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT oi.id, oi.menu_item_id, mi.title, oi.qty, oi.price_minor
		FROM order_items oi JOIN menu_items mi ON mi.id = oi.menu_item_id
		WHERE oi.order_id = $1
		ORDER BY oi.id`, orderID)
	if err != nil {
		return nil, fmt.Errorf("orders: items: %w", err)
	}
	defer rows.Close()
	var out []Item
	index := map[string]int{}
	for rows.Next() {
		var orderItemID string
		var it Item
		if err := rows.Scan(&orderItemID, &it.MenuItemID, &it.Title, &it.Qty, &it.PriceMinor); err != nil {
			return nil, fmt.Errorf("orders: scan item: %w", err)
		}
		index[orderItemID] = len(out)
		out = append(out, it)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	addonRows, err := s.pool.Query(ctx, `
		SELECT oia.order_item_id, COALESCE(oia.addon_id::text, ''), oia.title, oia.price_minor
		FROM order_item_addons oia
		JOIN order_items oi ON oi.id = oia.order_item_id
		WHERE oi.order_id = $1
		ORDER BY oia.title`, orderID)
	if err != nil {
		return nil, fmt.Errorf("orders: item addons: %w", err)
	}
	defer addonRows.Close()
	for addonRows.Next() {
		var orderItemID string
		var a ItemAddon
		if err := addonRows.Scan(&orderItemID, &a.AddonID, &a.Title, &a.PriceMinor); err != nil {
			return nil, fmt.Errorf("orders: scan item addon: %w", err)
		}
		if i, ok := index[orderItemID]; ok {
			out[i].Addons = append(out[i].Addons, a)
		}
	}
	return out, addonRows.Err()
}

// jsonRaw — marshaled event payload для публикации в WS.
func jsonRaw(v any) []byte {
	raw, err := json.Marshal(v)
	if err != nil {
		return []byte("{}")
	}
	return raw
}
