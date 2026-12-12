package orders

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/coder/websocket"

	"github.com/Incept10n/coffeely/backend/internal/auth"
	"github.com/Incept10n/coffeely/backend/internal/breaks"
	"github.com/Incept10n/coffeely/backend/internal/httpx"
	"github.com/Incept10n/coffeely/backend/internal/shifts"
)

// Hub — realtime v1: подписки по точке (позже Centrifugo).
type Hub struct {
	mu   sync.Mutex
	subs map[string]map[chan []byte]struct{}
}

func NewHub() *Hub { return &Hub{subs: make(map[string]map[chan []byte]struct{})} }

// UserChannel — канал клиента в общем Hub (отдельное пространство ключей).
func UserChannel(userID string) string { return "user:" + userID }

// Subscribe регистрирует подписчика точки; cancel отписывает.
func (h *Hub) Subscribe(pointID string) (<-chan []byte, func()) {
	ch := make(chan []byte, 32)
	h.mu.Lock()
	if h.subs[pointID] == nil {
		h.subs[pointID] = make(map[chan []byte]struct{})
	}
	h.subs[pointID][ch] = struct{}{}
	h.mu.Unlock()
	return ch, func() {
		h.mu.Lock()
		delete(h.subs[pointID], ch)
		if len(h.subs[pointID]) == 0 {
			delete(h.subs, pointID)
		}
		h.mu.Unlock()
		close(ch)
	}
}

// Publish рассылает событие всем подписчикам канала (не блокируясь).
func (h *Hub) Publish(channel string, event any) {
	h.publishRaw(channel, jsonRaw(event))
}

// publishRaw — то же, но с уже сериализованным событием (приходит из NOTIFY).
func (h *Hub) publishRaw(channel string, raw []byte) {
	h.mu.Lock()
	subs := make([]chan []byte, 0, len(h.subs[channel]))
	for ch := range h.subs[channel] {
		subs = append(subs, ch)
	}
	h.mu.Unlock()
	for _, ch := range subs {
		select {
		case ch <- raw:
		default: // подписчик не успевает — пропускаем (v1)
		}
	}
}

// Handlers — HTTP-хендлеры заказов (клиент) и KDS (бариста).
type Handlers struct {
	store  *Store
	bus    *Bus
	shifts *shifts.Store
	breaks *breaks.Store
}

// NewHandlers собирает хендлеры. bus, а не hub: публикация должна доходить до
// подписчиков на других репликах (см. realtime.go).
func NewHandlers(store *Store, bus *Bus, shiftStore *shifts.Store, breakStore *breaks.Store) *Handlers {
	return &Handlers{store: store, bus: bus, shifts: shiftStore, breaks: breakStore}
}

// --- клиент (v1; движок ёмкости и отмена — M4) ---

type createOrderRequest struct {
	PointID string `json:"point_id"`
	Items   []struct {
		MenuItemID string   `json:"menu_item_id"`
		Qty        int      `json:"qty"`
		Addons     []string `json:"addons"`
	} `json:"items"`
}

// POST /orders — создание заказа клиентом. Окно выдачи не передаётся:
// его назначает движок ёмкости по текущей очереди точки.
func (h *Handlers) Create(w http.ResponseWriter, r *http.Request) {
	session, ok := auth.FromContext(r.Context())
	if !ok || session.Role != "client" && session.Role != "barista" {
		httpx.WriteError(w, httpx.ErrForbidden)
		return
	}
	req, err := httpx.ReadJSON[createOrderRequest](r)
	if err != nil || req.PointID == "" || len(req.Items) == 0 {
		httpx.WriteError(w, httpx.ErrBadRequest)
		return
	}
	items := make([]CreateItem, len(req.Items))
	for i, it := range req.Items {
		items[i] = CreateItem{MenuItemID: it.MenuItemID, Qty: it.Qty, AddonIDs: it.Addons}
	}
	order, err := h.store.Create(r.Context(), req.PointID, session.UserID, items, timeNow())
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	event := json.RawMessage(jsonRaw(map[string]any{"type": "order_created", "order": order}))
	// Бариста точки — новый заказ в KDS; клиент — статус своего заказа.
	h.bus.Publish(r.Context(), order.PointID, event)
	h.bus.Publish(r.Context(), UserChannel(order.ClientID), event)
	httpx.WriteJSON(w, http.StatusCreated, order)
}

// GET /orders — «мои заказы»: активные сверху, затем история.
func (h *Handlers) List(w http.ResponseWriter, r *http.Request) {
	session, ok := auth.FromContext(r.Context())
	if !ok {
		httpx.WriteError(w, httpx.ErrUnauthorized)
		return
	}
	list, err := h.store.ListByClient(r.Context(), session.UserID, 30)
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"orders": list})
}

// GET /orders/{id} — статус заказа: владелец-клиент или бариста точки.
// Гость смотрит статус поллингом (realtime для клиента — M4/M5).
func (h *Handlers) ByID(w http.ResponseWriter, r *http.Request) {
	session, ok := auth.FromContext(r.Context())
	if !ok {
		httpx.WriteError(w, httpx.ErrUnauthorized)
		return
	}
	order, err := h.store.ByID(r.Context(), r.PathValue("id"))
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	if order.ClientID != session.UserID && session.Role != "barista" && session.Role != "owner" {
		httpx.WriteError(w, ErrForbiddenOrder)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, order)
}

// POST /orders/{id}/cancel — гость отменяет заказ до перевода в производство
// (статус paid). После «в работе» возвращаем 409: отмена только через кофейню.
// Тело необязательно: {reason} сохраняется в истории отмен, если гость его дал.
func (h *Handlers) CancelByClient(w http.ResponseWriter, r *http.Request) {
	session, ok := auth.FromContext(r.Context())
	if !ok || session.Role != "client" {
		httpx.WriteError(w, httpx.ErrForbidden)
		return
	}
	var req struct {
		Reason string `json:"reason"`
	}
	_ = json.NewDecoder(r.Body).Decode(&req)
	updated, err := h.store.CancelByClient(r.Context(), r.PathValue("id"), session.UserID, req.Reason, time.Now())
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	event := json.RawMessage(jsonRaw(map[string]any{"type": "order_status", "order": updated}))
	h.bus.Publish(r.Context(), updated.PointID, event)
	h.bus.Publish(r.Context(), UserChannel(updated.ClientID), event)
	httpx.WriteJSON(w, http.StatusOK, updated)
}

// --- бариста (KDS) ---

// QueueResponse — очередь с вычисленной срочностью (ядро AIK-11).
type QueueEntry struct {
	Order
	// until_deadline в секундах; отрицательный — промах
	UntilDeadline int64  `json:"until_deadline_seconds"`
	Urgency       string `json:"urgency"` // "later" | "soon" | "now" | "overdue"
}

// GET /barista/points — точки, где бариста работает сегодня (по графику);
// если графика на сегодня нет — основная точка аккаунта.
func (h *Handlers) Points(w http.ResponseWriter, r *http.Request) {
	session, ok := auth.FromContext(r.Context())
	if !ok || session.Role != "barista" {
		httpx.WriteError(w, httpx.ErrForbidden)
		return
	}
	now := time.Now()
	list, err := h.shifts.AccessiblePoints(r.Context(), session.UserID, now)
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	// Живой перерыв — свойство точки, а не смены: показываем его рядом с
	// точкой, чтобы бариста видел «на перерыве» ещё до открытия борды.
	for i := range list {
		endsAt, err := h.breaks.Active(r.Context(), list[i].ID, now)
		if err != nil {
			httpx.WriteError(w, err)
			return
		}
		state := breaks.StateAt(endsAt, now)
		list[i].OnBreak = state.Active
		list[i].BreakEndsAt = state.EndsAt
		list[i].BreakSecondsLeft = state.SecondsLeft
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"points": list})
}

type breakRequest struct {
	Minutes int `json:"minutes"`
}

// POST /barista/points/{id}/break — бариста уходит на перерыв на N минут.
// Точка для гостей закрывается до конца перерыва; повторный вызов продлевает
// или сокращает уже идущий перерыв.
func (h *Handlers) StartBreak(w http.ResponseWriter, r *http.Request) {
	session, ok := auth.FromContext(r.Context())
	if !ok || session.Role != "barista" {
		httpx.WriteError(w, httpx.ErrForbidden)
		return
	}
	req, err := httpx.ReadJSON[breakRequest](r)
	if err != nil {
		httpx.WriteError(w, httpx.ErrBadRequest)
		return
	}
	pointID := r.PathValue("id")
	allowed, err := h.shifts.CanWorkAt(r.Context(), session.UserID, pointID, time.Now())
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	if !allowed {
		httpx.WriteError(w, ErrForbiddenPoint)
		return
	}
	state, err := h.breaks.Start(r.Context(), pointID, session.UserID, req.Minutes, time.Now())
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	h.bus.Publish(r.Context(), pointID, json.RawMessage(jsonRaw(map[string]any{
		"type": "point_break", "break": state,
	})))
	httpx.WriteJSON(w, http.StatusOK, state)
}

// DELETE /barista/points/{id}/break — выйти с перерыва раньше времени.
func (h *Handlers) EndBreak(w http.ResponseWriter, r *http.Request) {
	session, ok := auth.FromContext(r.Context())
	if !ok || session.Role != "barista" {
		httpx.WriteError(w, httpx.ErrForbidden)
		return
	}
	pointID := r.PathValue("id")
	allowed, err := h.shifts.CanWorkAt(r.Context(), session.UserID, pointID, time.Now())
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	if !allowed {
		httpx.WriteError(w, ErrForbiddenPoint)
		return
	}
	state, err := h.breaks.End(r.Context(), pointID, time.Now())
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	h.bus.Publish(r.Context(), pointID, json.RawMessage(jsonRaw(map[string]any{
		"type": "point_break", "break": state,
	})))
	httpx.WriteJSON(w, http.StatusOK, state)
}

// GET /barista/shifts?from=YYYY-MM-DD&to=YYYY-MM-DD — собственный график.
func (h *Handlers) Shifts(w http.ResponseWriter, r *http.Request) {
	session, ok := auth.FromContext(r.Context())
	if !ok || session.Role != "barista" {
		httpx.WriteError(w, httpx.ErrForbidden)
		return
	}
	list, err := h.shifts.ListForBarista(r.Context(), session.UserID,
		r.URL.Query().Get("from"), r.URL.Query().Get("to"))
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"shifts": list})
}

// GET /barista/queue?point_id=... — активные заказы точки баристы. Без
// point_id берётся первая доступная сегодня точка; с point_id сервер
// проверяет, что бариста действительно на этой точке по графику.
func (h *Handlers) Queue(w http.ResponseWriter, r *http.Request) {
	session, ok := auth.FromContext(r.Context())
	if !ok || session.Role != "barista" {
		httpx.WriteError(w, httpx.ErrForbidden)
		return
	}
	available, err := h.shifts.AccessiblePoints(r.Context(), session.UserID, time.Now())
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	pointID := r.URL.Query().Get("point_id")
	if pointID == "" {
		if len(available) == 0 {
			httpx.WriteError(w, ErrNoShift)
			return
		}
		pointID = available[0].ID
	} else {
		allowed, err := h.shifts.CanWorkAt(r.Context(), session.UserID, pointID, time.Now())
		if err != nil {
			httpx.WriteError(w, err)
			return
		}
		if !allowed {
			httpx.WriteError(w, ErrForbiddenPoint)
			return
		}
	}
	orders, err := h.store.QueueOfPoint(r.Context(), pointID)
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	// Архив дня (выданные/отменённые) — последняя секция KDS-борды.
	history, err := h.store.HistoryOfPoint(r.Context(), pointID, 20)
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	cancelEnabled, err := h.store.CancelEnabled(r.Context(), pointID)
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	now := time.Now()
	breakEnd, err := h.breaks.Active(r.Context(), pointID, now)
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	entries := make([]QueueEntry, 0, len(orders)+len(history))
	for _, o := range orders {
		// У готового заказа дедлайн производства уже не актуален: важно окно
		// выдачи (pickup_seconds_left). Иначе борда показывает «промах» заказу,
		// который приготовили вовремя, а гость ещё не пришёл.
		if o.Status == StatusReady {
			entries = append(entries, QueueEntry{Order: o})
			continue
		}
		d := o.Deadline.Sub(now)
		entries = append(entries, QueueEntry{Order: o, UntilDeadline: int64(d / time.Second), Urgency: urgency(d)})
	}
	// Для закрытых заказов срочность не имеет смысла — поля пустые.
	for _, o := range history {
		entries = append(entries, QueueEntry{Order: o})
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"point_id":       pointID,
		"cancel_enabled": cancelEnabled,
		"break":          breaks.StateAt(breakEnd, now),
		"orders":         entries,
	})
}

// urgency — «№K7M2 — к 8:41, делать сейчас».
func urgency(d time.Duration) string {
	switch {
	case d < 0:
		return "overdue"
	case d < 2*time.Minute:
		return "now"
	case d < 5*time.Minute:
		return "soon"
	default:
		return "later"
	}
}

type statusRequest struct {
	Status string `json:"status"`
	// Reason — обязательный комментарий при отмене заказа.
	Reason string `json:"reason"`
}

// POST /barista/orders/{id}/status — смена статуса с валидацией перехода.
func (h *Handlers) SetStatus(w http.ResponseWriter, r *http.Request) {
	session, ok := auth.FromContext(r.Context())
	if !ok || session.Role != "barista" {
		httpx.WriteError(w, httpx.ErrForbidden)
		return
	}
	req, err := httpx.ReadJSON[statusRequest](r)
	if err != nil {
		httpx.WriteError(w, httpx.ErrBadRequest)
		return
	}

	order, err := h.store.ByID(r.Context(), r.PathValue("id"))
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	allowed, err := h.shifts.CanWorkAt(r.Context(), session.UserID, order.PointID, time.Now())
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	if !allowed {
		httpx.WriteError(w, ErrForbiddenPoint)
		return
	}

	updated, err := h.store.Transition(r.Context(), order.ID, session.UserID, req.Status, req.Reason, time.Now())
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	event := json.RawMessage(jsonRaw(map[string]any{"type": "order_status", "order": updated}))
	h.bus.Publish(r.Context(), order.PointID, event)
	h.bus.Publish(r.Context(), UserChannel(updated.ClientID), event)
	httpx.WriteJSON(w, http.StatusOK, updated)
}

// GET /barista/metrics?day=2026-11-15 — % дедлайнов, соблюдённых вовремя.
func (h *Handlers) Metrics(w http.ResponseWriter, r *http.Request) {
	session, ok := auth.FromContext(r.Context())
	if !ok || session.Role != "barista" {
		httpx.WriteError(w, httpx.ErrForbidden)
		return
	}
	available, err := h.shifts.AccessiblePoints(r.Context(), session.UserID, time.Now())
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	pointID := r.URL.Query().Get("point_id")
	if pointID == "" {
		if len(available) == 0 {
			httpx.WriteError(w, ErrNoShift)
			return
		}
		pointID = available[0].ID
	} else {
		allowed, err := h.shifts.CanWorkAt(r.Context(), session.UserID, pointID, time.Now())
		if err != nil {
			httpx.WriteError(w, err)
			return
		}
		if !allowed {
			httpx.WriteError(w, ErrForbiddenPoint)
			return
		}
	}
	day := time.Now()
	if q := r.URL.Query().Get("day"); q != "" {
		day, err = time.Parse("2006-01-02", q)
		if err != nil {
			httpx.WriteError(w, httpx.ErrBadRequest)
			return
		}
	}
	onTime, missed, err := h.store.Metrics(r.Context(), pointID, day)
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	total := onTime + missed
	pct := 0.0
	if total > 0 {
		pct = float64(onTime) / float64(total) * 100
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"day": day.Format("2006-01-02"), "on_time": onTime,
		"missed": missed, "on_time_pct": strconv.FormatFloat(pct, 'f', 1, 64),
	})
}

// GET /ws/points/{id}?token=JWT — realtime-канал точки для баристы.
// Токен в query, т.к. браузерные WS не умеют заголовки.
func (h *Handlers) PointWS(w http.ResponseWriter, r *http.Request) {
	session, ok := auth.FromContext(r.Context())
	if !ok || session.Role != "barista" {
		httpx.WriteError(w, httpx.ErrForbidden)
		return
	}
	pointID := r.PathValue("id")
	allowed, err := h.shifts.CanWorkAt(r.Context(), session.UserID, pointID, time.Now())
	if err != nil || !allowed {
		httpx.WriteError(w, ErrForbiddenPoint)
		return
	}

	conn, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	defer conn.Close(websocket.StatusInternalError, "server closing")
	clearServerDeadlines(w)

	events, cancel := h.bus.Subscribe(pointID)
	defer cancel()

	// reader: ловим закрытие клиентом
	wsCtx, wsCancel := context.WithCancel(r.Context())
	defer wsCancel()
	go func() {
		defer wsCancel()
		for {
			if _, _, err := conn.Read(wsCtx); err != nil {
				return
			}
		}
	}()

	for {
		select {
		case <-wsCtx.Done():
			conn.Close(websocket.StatusNormalClosure, "")
			return
		case msg, open := <-events:
			if !open {
				conn.Close(websocket.StatusNormalClosure, "")
				return
			}
			writeCtx, writeCancel := context.WithTimeout(wsCtx, 5*time.Second)
			err := conn.Write(writeCtx, websocket.MessageText, msg)
			writeCancel()
			if err != nil {
				slog.Debug("ws write failed", "err", err)
				return
			}
		}
	}
}

// GET /ws/orders — realtime-канал клиента: статусы его заказов без поллинга.
func (h *Handlers) UserWS(w http.ResponseWriter, r *http.Request) {
	session, ok := auth.FromContext(r.Context())
	if !ok {
		httpx.WriteError(w, httpx.ErrUnauthorized)
		return
	}

	conn, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	defer conn.Close(websocket.StatusInternalError, "server closing")
	clearServerDeadlines(w)

	events, cancel := h.bus.Subscribe(UserChannel(session.UserID))
	defer cancel()

	wsCtx, wsCancel := context.WithCancel(r.Context())
	defer wsCancel()
	go func() {
		defer wsCancel()
		for {
			if _, _, err := conn.Read(wsCtx); err != nil {
				return
			}
		}
	}()

	for {
		select {
		case <-wsCtx.Done():
			conn.Close(websocket.StatusNormalClosure, "")
			return
		case msg, open := <-events:
			if !open {
				conn.Close(websocket.StatusNormalClosure, "")
				return
			}
			writeCtx, writeCancel := context.WithTimeout(wsCtx, 5*time.Second)
			err := conn.Write(writeCtx, websocket.MessageText, msg)
			writeCancel()
			if err != nil {
				slog.Debug("ws write failed", "err", err)
				return
			}
		}
	}
}

// clearServerDeadlines снимает дедлайны, которые net/http поставил по
// WriteTimeout/ReadTimeout. Для hijacked-соединения (WebSocket) они не
// сбрасываются автоматически (golang/go#32314) — без этого запись в сокет
// отваливается через WriteTimeout, то есть долгая подписка жить не может.
func clearServerDeadlines(w http.ResponseWriter) {
	rc := http.NewResponseController(w)
	_ = rc.SetReadDeadline(time.Time{})
	_ = rc.SetWriteDeadline(time.Time{})
}

// timeNow — подменяется в тестах.
var timeNow = time.Now
