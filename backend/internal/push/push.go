// Package push — push-уведомления coffeely: реестр устройств, очередь
// отправки и провайдеры (FCM сейчас; RuStore/APNs — добавление нового Sender).
//
// Транспорт устроен так: приложение получает у провайдера токен устройства и
// присылает его на POST /devices; сервер складывает токен в device_tokens и
// при событии заказа кладёт задание в push_outbox (в той же транзакции, что и
// смена статуса), а фоновый воркер отправляет его через HTTP API провайдера.
// Уведомление — сигнал «посмотри», источник истины остаётся в GET /orders.
package push

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Incept10n/coffeely/backend/internal/orders"
)

// Провайдеры. Строки совпадают с CHECK в миграции 000019.
const (
	ProviderFCM     = "fcm"
	ProviderRuStore = "rustore"
	ProviderAPNs    = "apns"
)

// Виды уведомлений (kind в outbox). Текст собирается при отправке, поэтому
// формулировки можно менять без переписывания очереди.
const (
	KindNewOrder    = "new_order"   // баристе: новый заказ на точке
	KindOrderReady  = "order_ready" // гостю: заказ готов
	KindCancelled   = "order_cancelled"
	KindGuestCancel = "guest_cancelled" // баристе: гость отменил заказ
	KindUtilized    = "order_utilized"
	KindDeadline    = "deadline_soon" // баристе: до окна выдачи 2 минуты
)

const (
	// В окне выдачи 10 минут; пуш, который доехал позже, уже вреден.
	defaultTTL = 15 * time.Minute
	// Не больше N уведомлений в минуту на пользователя: защита от циклов.
	ratePerMinute = 5
	// Окно, в котором повторное событие с тем же dedup_key считается дублем.
	// Позже — это уже осознанный повтор (бариста откатил статус и вернул).
	dedupWindow       = 5 * time.Minute
	deadlineLookahead = 2 * time.Minute
)

// Device — токен устройства из БД.
type Device struct {
	ID       string
	Provider string
	Platform string
	Token    string
}

// Message — готовое к отправке уведомление.
type Message struct {
	Title  string
	Body   string
	Data   map[string]string
	Tag    string
	TTL    time.Duration
	Silent bool
}

// Sender — провайдер доставки. Возвращает токены, которые провайдер признал
// мёртвыми (приложение удалено) — их надо отозвать.
type Sender interface {
	Provider() string
	Send(ctx context.Context, tokens []string, msg Message) (dead []string, err error)
}

// Payload — факты события в outbox. Текст уведомления из них собирает render.
type Payload struct {
	OrderID      string        `json:"order_id"`
	Number       PayloadNumber `json:"number"`
	Status       string        `json:"status"`
	PointID      string        `json:"point_id"`
	PointTitle   string        `json:"point_title"`
	Timezone     string        `json:"timezone"`
	CancelReason string        `json:"cancel_reason"`
	SlotStart    time.Time     `json:"slot_start"`
	Items        int           `json:"items"`
}

// PayloadNumber — номер заказа в payload задания outbox.
//
// Миграция 000020 перевела номер из сквозного bigint в строку «LnLn». Задания,
// поставленные в очередь до деплоя, хранят номер числом, поэтому разбор
// принимает оба вида: уже принятое уведомление не должно потеряться из-за
// смены формата.
type PayloadNumber string

func (n *PayloadNumber) UnmarshalJSON(data []byte) error {
	data = bytes.TrimSpace(data)
	if len(data) == 0 || bytes.Equal(data, []byte("null")) {
		*n = ""
		return nil
	}
	if data[0] == '"' {
		var s string
		if err := json.Unmarshal(data, &s); err != nil {
			return err
		}
		*n = PayloadNumber(s)
		return nil
	}
	var num json.Number
	if err := json.Unmarshal(data, &num); err != nil {
		return err
	}
	*n = PayloadNumber(num.String())
	return nil
}

// Service — всё сразу: реестр устройств, очередь и отправка.
type Service struct {
	pool    *pgxpool.Pool
	store   *Store
	senders []Sender
	enabled bool
	tick    time.Duration
	now     func() time.Time
	log     *slog.Logger
}

// Options — параметры сервиса (в тестах подменяются).
type Options struct {
	Senders []Sender
	Enabled bool
	Tick    time.Duration
	Now     func() time.Time
	Logger  *slog.Logger
}

// NewWithSenders собирает сервис с явными провайдерами (тесты, будущие
// транспорты). enabled=false — сервис не отправляет и не пишет в очередь.
func NewWithSenders(pool *pgxpool.Pool, opt Options) *Service {
	if opt.Tick <= 0 {
		opt.Tick = 2 * time.Second
	}
	if opt.Now == nil {
		opt.Now = time.Now
	}
	if opt.Logger == nil {
		opt.Logger = slog.Default()
	}
	senders := make([]Sender, 0, len(opt.Senders))
	for _, s := range opt.Senders {
		if s != nil {
			senders = append(senders, s)
		}
	}
	return &Service{
		pool:    pool,
		store:   NewStore(pool),
		senders: senders,
		enabled: opt.Enabled && len(senders) > 0,
		tick:    opt.Tick,
		now:     opt.Now,
		log:     opt.Logger,
	}
}

// Enabled — включена ли отправка (нет креденшелов провайдера → выключена).
func (s *Service) Enabled() bool { return s.enabled }

// Store — реестр устройств (нужен хендлерам).
func (s *Service) Store() *Store { return s.store }

// Run поднимает воркер очереди и сканер дедлайнов.
func (s *Service) Run(ctx context.Context) {
	if !s.enabled {
		s.log.Info("push выключен: нет провайдера")
		return
	}
	s.log.Info("push включён", "providers", s.providers())
	go s.runOutbox(ctx)
	go s.runDeadlineScanner(ctx)
}

func (s *Service) providers() []string {
	out := make([]string, 0, len(s.senders))
	for _, snd := range s.senders {
		out = append(out, snd.Provider())
	}
	return out
}

// --- реестр устройств ---

// Store — SQL реестра устройств и очереди.
type Store struct {
	pool *pgxpool.Pool
}

func NewStore(pool *pgxpool.Pool) *Store { return &Store{pool: pool} }

// Register привязывает токен к пользователю. Тот же токен у другого аккаунта
// перепривязывается: устройство одно, и в нём сейчас другой человек.
func (s *Store) Register(ctx context.Context, userID, provider, platform, token, appVersion, deviceModel string) error {
	_, err := s.pool.Exec(ctx, `
		INSERT INTO device_tokens (user_id, provider, platform, token, app_version, device_model)
		VALUES ($1, $2, $3, $4, $5, $6)
		ON CONFLICT (provider, token) DO UPDATE SET
			user_id      = EXCLUDED.user_id,
			platform     = EXCLUDED.platform,
			app_version  = EXCLUDED.app_version,
			device_model = EXCLUDED.device_model,
			last_seen_at = now(),
			revoked_at   = NULL`,
		userID, provider, platform, token, appVersion, deviceModel,
	)
	if err != nil {
		return fmt.Errorf("push: register device: %w", err)
	}
	return nil
}

// Unregister отзывает токен. Только владелец: чужой токен отозвать нельзя,
// иначе можно было бы отключить уведомления другому человеку.
func (s *Store) Unregister(ctx context.Context, userID, token string) error {
	_, err := s.pool.Exec(ctx, `
		UPDATE device_tokens SET revoked_at = now()
		WHERE token = $1 AND user_id = $2 AND revoked_at IS NULL`,
		token, userID,
	)
	if err != nil {
		return fmt.Errorf("push: unregister device: %w", err)
	}
	return nil
}

// devicesOf — активные токены пользователя в порядке добавления.
func devicesOf(ctx context.Context, q querier, userID string) ([]Device, error) {
	rows, err := q.Query(ctx, `
		SELECT id, provider, platform, token FROM device_tokens
		WHERE user_id = $1 AND revoked_at IS NULL
		ORDER BY created_at`, userID)
	if err != nil {
		return nil, fmt.Errorf("push: devices: %w", err)
	}
	defer rows.Close()

	out := []Device{}
	for rows.Next() {
		var d Device
		if err := rows.Scan(&d.ID, &d.Provider, &d.Platform, &d.Token); err != nil {
			return nil, fmt.Errorf("push: scan device: %w", err)
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// revokeDead помечает токены, которые провайдер отверг.
func (s *Store) revokeDead(ctx context.Context, provider string, tokens []string) error {
	if len(tokens) == 0 {
		return nil
	}
	_, err := s.pool.Exec(ctx, `
		UPDATE device_tokens SET revoked_at = now()
		WHERE provider = $1 AND token = ANY($2) AND revoked_at IS NULL`,
		provider, tokens,
	)
	if err != nil {
		return fmt.Errorf("push: revoke dead: %w", err)
	}
	return nil
}

// --- очередь ---

// querier — общее у pgx.Tx и pgxpool.Pool: события пишутся в транзакции
// заказа, а сканер дедлайнов — напрямую.
type querier interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// Enqueue кладёт задание в outbox. dedupKey гасит дубли: повторное событие
// в пределах dedupWindow не отправляется второй раз, но более позднее
// считается новым (бариста откатил «Готов» и вернул — гость должен узнать).
func (s *Service) Enqueue(ctx context.Context, q querier, userID, kind, dedupKey string, p Payload) error {
	if !s.enabled || userID == "" {
		return nil
	}
	// Защита от штормов: не больше ratePerMinute уведомлений в минуту.
	var recent int
	if err := q.QueryRow(ctx, `
		SELECT count(*) FROM push_outbox
		WHERE user_id = $1 AND created_at > now() - interval '1 minute'`,
		userID,
	).Scan(&recent); err != nil {
		return fmt.Errorf("push: rate check: %w", err)
	}
	if recent >= ratePerMinute {
		s.log.Warn("push: слишком много уведомлений, пропускаю", "user", userID, "kind", kind)
		return nil
	}

	raw, err := json.Marshal(p)
	if err != nil {
		return fmt.Errorf("push: marshal payload: %w", err)
	}
	_, err = q.Exec(ctx, `
		INSERT INTO push_outbox (user_id, kind, dedup_key, payload)
		VALUES ($1, $2, $3, $4)
		ON CONFLICT (dedup_key) DO UPDATE SET
			payload    = EXCLUDED.payload,
			next_at    = now(),
			sent_at    = NULL,
			failed_at  = NULL,
			attempts   = 0,
			created_at = now()
		WHERE push_outbox.created_at < now() - $5::interval`,
		userID, kind, dedupKey, raw, fmt.Sprintf("%d seconds", int(dedupWindow.Seconds())),
	)
	if err != nil {
		return fmt.Errorf("push: enqueue: %w", err)
	}
	return nil
}

// --- события заказа ---

// NotifyOrderEvent — хук orders.Store: превращает изменение заказа в задания
// очереди. Вызывается внутри транзакции заказа, ошибки только логируются.
func (s *Service) NotifyOrderEvent(ctx context.Context, tx pgx.Tx, ev orders.Event) {
	if !s.enabled {
		return
	}
	now := s.now()
	pointTitle, tz := pointInfo(ctx, tx, ev.Order.PointID)

	base := Payload{
		OrderID:    ev.Order.ID,
		Number:     PayloadNumber(ev.Order.Number),
		Status:     ev.Order.Status,
		PointID:    ev.Order.PointID,
		PointTitle: pointTitle,
		Timezone:   tz,
		SlotStart:  ev.Order.SlotStart,
		Items:      ev.Items,
	}

	switch ev.Kind {
	case "created":
		for _, baristaID := range onShiftBaristas(ctx, tx, ev.Order.PointID, now) {
			s.enqueueEvent(ctx, tx, baristaID, KindNewOrder, base, now)
		}

	case orders.StatusReady:
		base.CancelReason = ev.Order.CancelReason
		s.enqueueEvent(ctx, tx, ev.Order.ClientID, KindOrderReady, base, now)

	case orders.StatusCancelled:
		base.CancelReason = ev.Order.CancelReason
		if ev.ActorID == ev.Order.ClientID {
			// Гость передумал: баристе нужно погасить заказ на борде.
			for _, baristaID := range onShiftBaristas(ctx, tx, ev.Order.PointID, now) {
				s.enqueueEvent(ctx, tx, baristaID, KindGuestCancel, base, now)
			}
			return
		}
		s.enqueueEvent(ctx, tx, ev.Order.ClientID, KindCancelled, base, now)

	case orders.StatusUtilized:
		s.enqueueEvent(ctx, tx, ev.Order.ClientID, KindUtilized, base, now)
	}
}

// enqueueEvent ставит уведомление о конкретном переходе статуса. Ключ дедупа
// включает момент перехода: событие статуса случается ровно один раз, а
// повторное «Готов» после возврата в работу — это новое событие, и гость
// должен получить пуш снова, даже если с прошлого прошло меньше dedupWindow.
func (s *Service) enqueueEvent(ctx context.Context, q querier, userID, kind string, p Payload, at time.Time) {
	dedup := fmt.Sprintf("%s:%s:%s:%d", kind, p.OrderID, userID, at.UnixNano())
	if err := s.Enqueue(ctx, q, userID, kind, dedup, p); err != nil {
		s.log.Error("push: enqueue", "kind", kind, "user", userID, "err", err)
	}
}

// pointInfo — название и таймзона точки: время в тексте должно быть местным.
func pointInfo(ctx context.Context, q querier, pointID string) (title, tz string) {
	if pointID == "" {
		return "", ""
	}
	err := q.QueryRow(ctx, `SELECT COALESCE(title, ''), COALESCE(timezone, '') FROM points WHERE id = $1`, pointID).
		Scan(&title, &tz)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		slog.Warn("push: point info", "err", err, "point", pointID)
	}
	return title, tz
}

// onShiftBaristas — кто по графику работает на точке сейчас. Это не то же
// самое, что подписчики WS-канала точки: пуш нужен даже тем, у кого
// приложение закрыто. Если график на сегодня не заведён, работает старая
// привязка barista_points — ровно как в shifts.AccessiblePoints.
func onShiftBaristas(ctx context.Context, q querier, pointID string, now time.Time) []string {
	rows, err := q.Query(ctx, `
		SELECT DISTINCT u.id::text
		FROM users u
		JOIN points p ON p.id = $1
		JOIN barista_shifts s
		  ON s.barista_id = u.id
		 AND s.point_id = p.id
		 AND s.work_date = ($2::timestamptz AT TIME ZONE p.timezone)::date
		WHERE u.role = 'barista'
		UNION
		SELECT DISTINCT u.id::text
		FROM users u
		JOIN barista_points bp ON bp.user_id = u.id AND bp.point_id = $1
		JOIN points p ON p.id = bp.point_id
		WHERE u.role = 'barista'
		  AND NOT EXISTS (
		      SELECT 1 FROM barista_shifts s2
		      WHERE s2.barista_id = u.id
		        AND s2.work_date = ($2::timestamptz AT TIME ZONE p.timezone)::date
		  )`,
		pointID, now,
	)
	if err != nil {
		slog.Warn("push: on-shift baristas", "err", err, "point", pointID)
		return nil
	}
	defer rows.Close()

	out := []string{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			slog.Warn("push: scan barista", "err", err)
			return out
		}
		out = append(out, id)
	}
	return out
}

// normalizeProvider — провайдер из запроса приложения; неизвестный → fcm.
func normalizeProvider(v string) string {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case ProviderRuStore:
		return ProviderRuStore
	case ProviderAPNs, "ios":
		return ProviderAPNs
	default:
		return ProviderFCM
	}
}

func normalizePlatform(v string) string {
	if strings.EqualFold(strings.TrimSpace(v), "ios") {
		return "ios"
	}
	return "android"
}
