package admin

// Аналитика кабинета владельца: только его точки и заказы. Это не внутренняя
// админка создателей (internal/superadmin) и не CRM-биллинг — владелец видит
// свою кофейню: заказы, деньги, дедлайны, отмены и загрузку по часам.

import (
	"context"
	"fmt"
	"math"
	"time"
)

// OwnerWindow — окно отчёта (московские даты).
type OwnerWindow struct {
	Days int    `json:"days"`
	From string `json:"from"`
	To   string `json:"to"`
}

// OwnerTotals — сводные показатели владельца за окно.
type OwnerTotals struct {
	Orders       int64 `json:"orders"`
	GivenOut     int64 `json:"given_out"`
	Cancelled    int64 `json:"cancelled"`
	Utilized     int64 `json:"utilized"`
	ActiveOrders int64 `json:"active_orders"`
	OverdueNow   int64 `json:"overdue_now"`

	RevenueMinor int64   `json:"revenue_minor"`
	AOVMinor     int64   `json:"aov_minor"`
	OnTime       int64   `json:"on_time"`
	Missed       int64   `json:"missed"`
	OnTimePct    float64 `json:"on_time_pct"`

	AvgMakeSeconds        int64 `json:"avg_make_seconds"`
	AvgPickupDelaySeconds int64 `json:"avg_pickup_delay_seconds"`

	RepeatClients     int64   `json:"repeat_clients"`
	ClientsWithOrders int64   `json:"clients_with_orders"`
	RepeatRatePct     float64 `json:"repeat_rate_pct"`
}

// OwnerDaily — день ряда.
type OwnerDaily struct {
	Date         string `json:"date"`
	Orders       int64  `json:"orders"`
	GivenOut     int64  `json:"given_out"`
	Cancelled    int64  `json:"cancelled"`
	Utilized     int64  `json:"utilized"`
	RevenueMinor int64  `json:"revenue_minor"`
}

// OwnerPoint — показатели точки.
type OwnerPoint struct {
	ID      string `json:"id"`
	Title   string `json:"title"`
	Address string `json:"address"`

	Orders       int64 `json:"orders"`
	GivenOut     int64 `json:"given_out"`
	Cancelled    int64 `json:"cancelled"`
	Utilized     int64 `json:"utilized"`
	RevenueMinor int64 `json:"revenue_minor"`
	AOVMinor     int64 `json:"aov_minor"`

	OnTime    int64   `json:"on_time"`
	Missed    int64   `json:"missed"`
	OnTimePct float64 `json:"on_time_pct"`

	ActiveOrders int64 `json:"active_orders"`
	OverdueNow   int64 `json:"overdue_now"`

	OnBreak          bool  `json:"on_break"`
	BreakSecondsLeft int64 `json:"break_seconds_left"`
}

// OwnerBucket — срез по часу (0–23) или дню недели (1–7).
type OwnerBucket struct {
	Key    int   `json:"key"`
	Orders int64 `json:"orders"`
}

// OwnerTopItem — позиция меню по выручке.
type OwnerTopItem struct {
	Title        string `json:"title"`
	Qty          int64  `json:"qty"`
	RevenueMinor int64  `json:"revenue_minor"`
}

// OwnerCancelReason — причина отмены.
type OwnerCancelReason struct {
	Reason string `json:"reason"`
	Count  int64  `json:"count"`
}

// OwnerBarista — вклад баристы за период: кто выдал больше заказов и на какую
// сумму. Приписываем заказ баристе по событию given_out (кто отдал гостю).
type OwnerBarista struct {
	ID           string `json:"id"`
	Name         string `json:"name"`
	Orders       int64  `json:"orders"`
	RevenueMinor int64  `json:"revenue_minor"`
	Cancelled    int64  `json:"cancelled"`
}

// OwnerCancellation — конкретная отмена: что, где, почему и кто нажал.
// Нужна владельцу, чтобы разобрать спорный случай и увидеть, какой именно
// бариста (или гость) отменил заказ.
type OwnerCancellation struct {
	ID         string `json:"id"`
	Number     int64  `json:"number"`
	PointTitle string `json:"point_title"`
	Reason     string `json:"reason"`
	TotalMinor int64  `json:"total_minor"`
	CreatedAt  string `json:"created_at"`
	Actor      string `json:"actor"`
	ActorRole  string `json:"actor_role"`
}

// OwnerAnalytics — полный отчёт владельца.
type OwnerAnalytics struct {
	Window        OwnerWindow         `json:"window"`
	Totals        OwnerTotals         `json:"totals"`
	Daily         []OwnerDaily        `json:"daily"`
	Points        []OwnerPoint        `json:"points"`
	Hours         []OwnerBucket       `json:"hours"`
	Weekdays      []OwnerBucket       `json:"weekdays"`
	TopItems      []OwnerTopItem      `json:"top_items"`
	CancelReasons []OwnerCancelReason `json:"cancel_reasons"`
	Cancellations []OwnerCancellation `json:"cancellations"`
	Baristas      []OwnerBarista      `json:"baristas"`
	PointsOnBreak int64               `json:"points_on_break"`
}

// OwnerAnalytics собирает отчёт владельца за последние days дней.
func (s *Store) OwnerAnalytics(ctx context.Context, ownerID string, days int, now time.Time) (OwnerAnalytics, error) {
	loc, err := time.LoadLocation("Europe/Moscow")
	if err != nil {
		return OwnerAnalytics{}, fmt.Errorf("admin analytics: tz: %w", err)
	}
	localNow := now.In(loc)
	today := time.Date(localNow.Year(), localNow.Month(), localNow.Day(), 0, 0, 0, 0, loc)
	from := today.AddDate(0, 0, -(days - 1))

	a := OwnerAnalytics{
		Window: OwnerWindow{
			Days: days,
			From: from.Format("2006-01-02"),
			To:   today.Format("2006-01-02"),
		},
	}

	t := &a.Totals
	err = s.pool.QueryRow(ctx, `
		SELECT
		 (SELECT count(*) FROM orders o JOIN points p ON p.id = o.point_id
		     WHERE p.owner_id = $1 AND o.created_at >= $2),
		 (SELECT count(*) FROM orders o JOIN points p ON p.id = o.point_id
		     WHERE p.owner_id = $1 AND o.created_at >= $2 AND o.status = 'given_out'),
		 (SELECT count(*) FROM orders o JOIN points p ON p.id = o.point_id
		     WHERE p.owner_id = $1 AND o.created_at >= $2 AND o.status = 'cancelled'),
		 (SELECT count(*) FROM orders o JOIN points p ON p.id = o.point_id
		     WHERE p.owner_id = $1 AND o.created_at >= $2 AND o.status = 'utilized'),
		 (SELECT count(*) FROM orders o JOIN points p ON p.id = o.point_id
		     WHERE p.owner_id = $1 AND o.status IN ('paid', 'in_production', 'ready')),
		 (SELECT count(*) FROM orders o JOIN points p ON p.id = o.point_id
		     WHERE p.owner_id = $1 AND o.status IN ('paid', 'in_production', 'ready')
		       AND o.deadline_at < now()),
		 (SELECT coalesce(sum(o.total_minor), 0) FROM orders o JOIN points p ON p.id = o.point_id
		     WHERE p.owner_id = $1 AND o.created_at >= $2 AND o.status = 'given_out'),
		 (SELECT coalesce(round(avg(o.total_minor)), 0)::bigint
		     FROM orders o JOIN points p ON p.id = o.point_id
		     WHERE p.owner_id = $1 AND o.created_at >= $2 AND o.status = 'given_out')`,
		ownerID, from,
	).Scan(&t.Orders, &t.GivenOut, &t.Cancelled, &t.Utilized,
		&t.ActiveOrders, &t.OverdueNow, &t.RevenueMinor, &t.AOVMinor)
	if err != nil {
		return a, fmt.Errorf("admin analytics: totals: %w", err)
	}

	var avgLateness float64
	err = s.pool.QueryRow(ctx, `
		WITH outs AS (
			SELECT DISTINCT ON (ev.order_id) ev.order_id, ev.at, o.deadline_at
			FROM order_events ev
			JOIN orders o ON o.id = ev.order_id
			JOIN points p ON p.id = o.point_id
			WHERE ev.event = 'given_out' AND ev.at >= $2 AND p.owner_id = $1
			ORDER BY ev.order_id, ev.at
		)
		SELECT count(*) FILTER (WHERE at <= deadline_at),
		       count(*) FILTER (WHERE at > deadline_at),
		       coalesce(avg(extract(epoch FROM (at - deadline_at)))
		                FILTER (WHERE at > deadline_at), 0)
		FROM outs`, ownerID, from,
	).Scan(&t.OnTime, &t.Missed, &avgLateness)
	if err != nil {
		return a, fmt.Errorf("admin analytics: deadlines: %w", err)
	}
	_ = avgLateness
	if total := t.OnTime + t.Missed; total > 0 {
		t.OnTimePct = round1(float64(t.OnTime) / float64(total) * 100)
	}

	var makeDur, pickupDelay float64
	err = s.pool.QueryRow(ctx, `
		WITH ev AS (
			SELECT o.id,
			       min(e.at) FILTER (WHERE e.event = 'in_production') AS started,
			       min(e.at) FILTER (WHERE e.event = 'ready')         AS ready,
			       min(e.at) FILTER (WHERE e.event = 'given_out')     AS done
			FROM orders o
			JOIN points p ON p.id = o.point_id
			JOIN order_events e ON e.order_id = o.id
			WHERE p.owner_id = $1 AND o.created_at >= $2
			GROUP BY o.id
		)
		SELECT
		 coalesce(avg(extract(epoch FROM (ready - started)))
		          FILTER (WHERE ready IS NOT NULL AND started IS NOT NULL AND ready >= started), 0),
		 coalesce(avg(extract(epoch FROM (done - ready)))
		          FILTER (WHERE done IS NOT NULL AND ready IS NOT NULL AND done >= ready), 0)
		FROM ev`, ownerID, from,
	).Scan(&makeDur, &pickupDelay)
	if err != nil {
		return a, fmt.Errorf("admin analytics: stage durations: %w", err)
	}
	t.AvgMakeSeconds = int64(makeDur)
	t.AvgPickupDelaySeconds = int64(pickupDelay)

	err = s.pool.QueryRow(ctx, `
		SELECT count(*) FILTER (WHERE c > 1), count(*)
		FROM (
			SELECT o.client_id, count(*) AS c
			FROM orders o
			JOIN points p ON p.id = o.point_id
			WHERE o.status = 'given_out' AND p.owner_id = $1
			GROUP BY o.client_id
		) q`, ownerID,
	).Scan(&t.RepeatClients, &t.ClientsWithOrders)
	if err != nil {
		return a, fmt.Errorf("admin analytics: retention: %w", err)
	}
	if t.ClientsWithOrders > 0 {
		t.RepeatRatePct = round1(float64(t.RepeatClients) / float64(t.ClientsWithOrders) * 100)
	}

	if a.Daily, err = s.ownerDaily(ctx, ownerID, from, days, loc); err != nil {
		return a, err
	}
	if a.Points, err = s.ownerPoints(ctx, ownerID, from, now); err != nil {
		return a, err
	}
	if a.Hours, err = s.ownerHours(ctx, ownerID, from); err != nil {
		return a, err
	}
	if a.Weekdays, err = s.ownerWeekdays(ctx, ownerID, from); err != nil {
		return a, err
	}
	if a.TopItems, err = s.ownerTopItems(ctx, ownerID, from); err != nil {
		return a, err
	}
	if a.CancelReasons, err = s.ownerCancelReasons(ctx, ownerID, from); err != nil {
		return a, err
	}
	if a.Cancellations, err = s.ownerCancellations(ctx, ownerID, from); err != nil {
		return a, err
	}
	if a.Baristas, err = s.ownerBaristas(ctx, ownerID, from); err != nil {
		return a, err
	}
	err = s.pool.QueryRow(ctx, `
		SELECT count(*) FROM point_breaks b
		JOIN points p ON p.id = b.point_id
		WHERE p.owner_id = $1 AND b.starts_at <= $2 AND b.ends_at > $2`,
		ownerID, now,
	).Scan(&a.PointsOnBreak)
	if err != nil {
		return a, fmt.Errorf("admin analytics: breaks: %w", err)
	}
	return a, nil
}

func (s *Store) ownerDaily(ctx context.Context, ownerID string, from time.Time, days int, loc *time.Location) ([]OwnerDaily, error) {
	byDate := make(map[string]OwnerDaily, days)
	rows, err := s.pool.Query(ctx, `
		SELECT to_char((o.created_at AT TIME ZONE p.timezone)::date, 'YYYY-MM-DD'),
		       count(*),
		       count(*) FILTER (WHERE o.status = 'given_out'),
		       count(*) FILTER (WHERE o.status = 'cancelled'),
		       count(*) FILTER (WHERE o.status = 'utilized'),
		       coalesce(sum(o.total_minor) FILTER (WHERE o.status = 'given_out'), 0)
		FROM orders o
		JOIN points p ON p.id = o.point_id
		WHERE p.owner_id = $1 AND o.created_at >= $2
		GROUP BY 1
		ORDER BY 1`, ownerID, from)
	if err != nil {
		return nil, fmt.Errorf("admin analytics: daily: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var d OwnerDaily
		if err := rows.Scan(&d.Date, &d.Orders, &d.GivenOut, &d.Cancelled,
			&d.Utilized, &d.RevenueMinor); err != nil {
			return nil, fmt.Errorf("admin analytics: daily scan: %w", err)
		}
		byDate[d.Date] = d
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	out := make([]OwnerDaily, 0, days)
	for i := 0; i < days; i++ {
		date := from.In(loc).AddDate(0, 0, i).Format("2006-01-02")
		if d, ok := byDate[date]; ok {
			out = append(out, d)
		} else {
			out = append(out, OwnerDaily{Date: date})
		}
	}
	return out, nil
}

func (s *Store) ownerPoints(ctx context.Context, ownerID string, from, now time.Time) ([]OwnerPoint, error) {
	rows, err := s.pool.Query(ctx, `
		WITH agg AS (
			SELECT p.id,
			       count(o.id) FILTER (WHERE o.created_at >= $2) AS orders,
			       count(o.id) FILTER (WHERE o.created_at >= $2 AND o.status = 'given_out') AS given_out,
			       count(o.id) FILTER (WHERE o.created_at >= $2 AND o.status = 'cancelled') AS cancelled,
			       count(o.id) FILTER (WHERE o.created_at >= $2 AND o.status = 'utilized') AS utilized,
			       coalesce(sum(o.total_minor) FILTER (WHERE o.created_at >= $2 AND o.status = 'given_out'), 0) AS revenue,
			       coalesce(round(avg(o.total_minor) FILTER (WHERE o.created_at >= $2 AND o.status = 'given_out')), 0)::bigint AS aov,
			       count(o.id) FILTER (WHERE o.status IN ('paid', 'in_production', 'ready')) AS active_orders,
			       count(o.id) FILTER (WHERE o.status IN ('paid', 'in_production', 'ready')
			                            AND o.deadline_at < now()) AS overdue
			FROM points p
			LEFT JOIN orders o ON o.point_id = p.id
			WHERE p.owner_id = $1 AND p.deleted_at IS NULL
			GROUP BY p.id
		),
		outs AS (
			SELECT DISTINCT ON (ev.order_id) ev.order_id, o.point_id, ev.at, o.deadline_at
			FROM order_events ev
			JOIN orders o ON o.id = ev.order_id
			JOIN points p ON p.id = o.point_id
			WHERE ev.event = 'given_out' AND ev.at >= $2 AND p.owner_id = $1
			ORDER BY ev.order_id, ev.at
		),
		deadlines AS (
			SELECT point_id,
			       count(*) FILTER (WHERE at <= deadline_at) AS on_time,
			       count(*) FILTER (WHERE at > deadline_at) AS missed
			FROM outs GROUP BY point_id
		)
		SELECT p.id, p.title, coalesce(p.address, ''),
		       coalesce(a.orders, 0), coalesce(a.given_out, 0), coalesce(a.cancelled, 0),
		       coalesce(a.utilized, 0), coalesce(a.revenue, 0), coalesce(a.aov, 0),
		       coalesce(a.active_orders, 0), coalesce(a.overdue, 0),
		       coalesce(d.on_time, 0), coalesce(d.missed, 0),
		       ab.ends_at
		FROM points p
		LEFT JOIN agg a ON a.id = p.id
		LEFT JOIN deadlines d ON d.point_id = p.id
		LEFT JOIN LATERAL (
			SELECT b.ends_at FROM point_breaks b
			WHERE b.point_id = p.id AND b.starts_at <= $3 AND b.ends_at > $3
			ORDER BY b.starts_at DESC LIMIT 1
		) ab ON true
		WHERE p.owner_id = $1 AND p.deleted_at IS NULL
		ORDER BY p.created_at`, ownerID, from, now)
	if err != nil {
		return nil, fmt.Errorf("admin analytics: points: %w", err)
	}
	defer rows.Close()

	out := []OwnerPoint{}
	for rows.Next() {
		var p OwnerPoint
		var breakEnd *time.Time
		if err := rows.Scan(&p.ID, &p.Title, &p.Address,
			&p.Orders, &p.GivenOut, &p.Cancelled, &p.Utilized, &p.RevenueMinor, &p.AOVMinor,
			&p.ActiveOrders, &p.OverdueNow, &p.OnTime, &p.Missed, &breakEnd); err != nil {
			return nil, fmt.Errorf("admin analytics: point scan: %w", err)
		}
		if p.OnTime+p.Missed > 0 {
			p.OnTimePct = round1(float64(p.OnTime) / float64(p.OnTime+p.Missed) * 100)
		}
		if breakEnd != nil && breakEnd.After(now) {
			p.OnBreak = true
			p.BreakSecondsLeft = int64(breakEnd.Sub(now) / time.Second)
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

func (s *Store) ownerHours(ctx context.Context, ownerID string, from time.Time) ([]OwnerBucket, error) {
	byHour := make(map[int]int64, 24)
	rows, err := s.pool.Query(ctx, `
		SELECT extract(hour FROM (o.created_at AT TIME ZONE p.timezone))::int, count(*)
		FROM orders o
		JOIN points p ON p.id = o.point_id
		WHERE p.owner_id = $1 AND o.created_at >= $2
		GROUP BY 1`, ownerID, from)
	if err != nil {
		return nil, fmt.Errorf("admin analytics: hours: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var h int
		var n int64
		if err := rows.Scan(&h, &n); err != nil {
			return nil, fmt.Errorf("admin analytics: hours scan: %w", err)
		}
		byHour[h] = n
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	out := make([]OwnerBucket, 24)
	for h := 0; h < 24; h++ {
		out[h] = OwnerBucket{Key: h, Orders: byHour[h]}
	}
	return out, nil
}

func (s *Store) ownerWeekdays(ctx context.Context, ownerID string, from time.Time) ([]OwnerBucket, error) {
	byDay := make(map[int]int64, 7)
	rows, err := s.pool.Query(ctx, `
		SELECT extract(isodow FROM (o.created_at AT TIME ZONE p.timezone))::int, count(*)
		FROM orders o
		JOIN points p ON p.id = o.point_id
		WHERE p.owner_id = $1 AND o.created_at >= $2
		GROUP BY 1`, ownerID, from)
	if err != nil {
		return nil, fmt.Errorf("admin analytics: weekdays: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var d int
		var n int64
		if err := rows.Scan(&d, &n); err != nil {
			return nil, fmt.Errorf("admin analytics: weekdays scan: %w", err)
		}
		byDay[d] = n
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	out := make([]OwnerBucket, 7)
	for d := 1; d <= 7; d++ {
		out[d-1] = OwnerBucket{Key: d, Orders: byDay[d]}
	}
	return out, nil
}

func (s *Store) ownerTopItems(ctx context.Context, ownerID string, from time.Time) ([]OwnerTopItem, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT mi.title, sum(oi.qty)::bigint, sum(oi.qty * oi.price_minor)::bigint
		FROM order_items oi
		JOIN orders o ON o.id = oi.order_id
		JOIN menu_items mi ON mi.id = oi.menu_item_id
		JOIN points p ON p.id = o.point_id
		WHERE p.owner_id = $1 AND o.created_at >= $2 AND o.status <> 'cancelled'
		GROUP BY mi.title
		ORDER BY 3 DESC, 2 DESC
		LIMIT 12`, ownerID, from)
	if err != nil {
		return nil, fmt.Errorf("admin analytics: top items: %w", err)
	}
	defer rows.Close()
	out := []OwnerTopItem{}
	for rows.Next() {
		var it OwnerTopItem
		if err := rows.Scan(&it.Title, &it.Qty, &it.RevenueMinor); err != nil {
			return nil, fmt.Errorf("admin analytics: top item scan: %w", err)
		}
		out = append(out, it)
	}
	return out, rows.Err()
}

func (s *Store) ownerCancelReasons(ctx context.Context, ownerID string, from time.Time) ([]OwnerCancelReason, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT COALESCE(NULLIF(trim(o.cancel_reason), ''), 'без причины'), count(*)
		FROM orders o
		JOIN points p ON p.id = o.point_id
		WHERE p.owner_id = $1 AND o.status = 'cancelled' AND o.created_at >= $2
		GROUP BY 1
		ORDER BY 2 DESC, 1
		LIMIT 20`, ownerID, from)
	if err != nil {
		return nil, fmt.Errorf("admin analytics: cancel reasons: %w", err)
	}
	defer rows.Close()
	out := []OwnerCancelReason{}
	for rows.Next() {
		var r OwnerCancelReason
		if err := rows.Scan(&r.Reason, &r.Count); err != nil {
			return nil, fmt.Errorf("admin analytics: cancel reason scan: %w", err)
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// ownerBaristas — рейтинг барист: сколько заказов каждый выдал и на какую
// сумму. Заказ приписывается автору события given_out (кто отдал гостю).
// Если бариста нет среди продавцов, но аккаунт принадлежит владельцу, он всё
// равно попадает в список с нулями — чтобы владелец видел всю команду.
func (s *Store) ownerBaristas(ctx context.Context, ownerID string, from time.Time) ([]OwnerBarista, error) {
	rows, err := s.pool.Query(ctx, `
		WITH outs AS (
			SELECT DISTINCT ON (ev.order_id) ev.order_id, ev.actor_id
			FROM order_events ev
			JOIN orders o ON o.id = ev.order_id
			JOIN points p ON p.id = o.point_id
			WHERE ev.event = 'given_out' AND o.created_at >= $2 AND p.owner_id = $1
			ORDER BY ev.order_id, ev.at DESC
		),
		sold AS (
			SELECT outs.actor_id,
			       count(*)::bigint AS orders,
			       coalesce(sum(o.total_minor), 0)::bigint AS revenue
			FROM outs
			JOIN orders o ON o.id = outs.order_id
			GROUP BY outs.actor_id
		),
		canc AS (
			SELECT ev.actor_id, count(*)::bigint AS cancelled
			FROM order_events ev
			JOIN orders o ON o.id = ev.order_id
			JOIN points p ON p.id = o.point_id
			WHERE ev.event = 'cancelled' AND o.created_at >= $2 AND p.owner_id = $1
			GROUP BY ev.actor_id
		),
		people AS (
			SELECT u.id, u.email::text AS email
			FROM users u
			WHERE (u.owner_id = $1 AND u.role = 'barista')
			   OR u.id IN (SELECT actor_id FROM outs WHERE actor_id IS NOT NULL)
		)
		SELECT people.id::text, people.email,
		       coalesce(s.orders, 0), coalesce(s.revenue, 0), coalesce(c.cancelled, 0)
		FROM people
		LEFT JOIN sold s ON s.actor_id = people.id
		LEFT JOIN canc c ON c.actor_id = people.id
		ORDER BY coalesce(s.revenue, 0) DESC, coalesce(s.orders, 0) DESC, people.email`,
		ownerID, from)
	if err != nil {
		return nil, fmt.Errorf("admin analytics: baristas: %w", err)
	}
	defer rows.Close()
	out := []OwnerBarista{}
	for rows.Next() {
		var b OwnerBarista
		if err := rows.Scan(&b.ID, &b.Name, &b.Orders, &b.RevenueMinor, &b.Cancelled); err != nil {
			return nil, fmt.Errorf("admin analytics: barista scan: %w", err)
		}
		out = append(out, b)
	}
	return out, rows.Err()
}

// ownerCancellations — последние отмены с автором. Автор берётся из последнего
// события cancelled: бариста, владелец или гость — для разбора спорных случаев.
func (s *Store) ownerCancellations(ctx context.Context, ownerID string, from time.Time) ([]OwnerCancellation, error) {
	rows, err := s.pool.Query(ctx, `
		WITH last AS (
			SELECT DISTINCT ON (ev.order_id) ev.order_id, ev.actor_id
			FROM order_events ev
			JOIN orders o ON o.id = ev.order_id
			JOIN points p ON p.id = o.point_id
			WHERE ev.event = 'cancelled' AND o.created_at >= $2 AND p.owner_id = $1
			ORDER BY ev.order_id, ev.at DESC
		)
		SELECT o.id, o.order_number, p.title,
		       COALESCE(NULLIF(trim(o.cancel_reason), ''), 'без причины'),
		       o.total_minor,
		       to_char(o.created_at AT TIME ZONE p.timezone, 'YYYY-MM-DD HH24:MI'),
		       COALESCE(u.email::text, ''), COALESCE(u.role::text, '')
		FROM orders o
		JOIN points p ON p.id = o.point_id
		LEFT JOIN last l ON l.order_id = o.id
		LEFT JOIN users u ON u.id = l.actor_id
		WHERE o.status = 'cancelled' AND o.created_at >= $2 AND p.owner_id = $1
		ORDER BY o.created_at DESC
		LIMIT 500`, ownerID, from)
	if err != nil {
		return nil, fmt.Errorf("admin analytics: cancellations: %w", err)
	}
	defer rows.Close()
	out := []OwnerCancellation{}
	for rows.Next() {
		var c OwnerCancellation
		if err := rows.Scan(&c.ID, &c.Number, &c.PointTitle, &c.Reason,
			&c.TotalMinor, &c.CreatedAt, &c.Actor, &c.ActorRole); err != nil {
			return nil, fmt.Errorf("admin analytics: cancellation scan: %w", err)
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

func round1(v float64) float64 { return math.Round(v*10) / 10 }
