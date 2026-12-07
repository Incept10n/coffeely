package push

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

const (
	outboxBatch    = 10
	outboxMaxTries = 10
	scanInterval   = 30 * time.Second
)

// backoff — паузы между попытками: сеть/FCM моргнули, но «заказ готов» ещё
// имеет смысл доставить в пределах окна выдачи.
var backoff = []time.Duration{
	10 * time.Second, 30 * time.Second, 2 * time.Minute, 5 * time.Minute, 15 * time.Minute,
	30 * time.Minute, time.Hour,
}

// Drain — синхронно прогнать очередь (тесты и ручной флаш при разборе
// инцидента: «уведомления не уходят» → отправить накопленное сразу).
func (s *Service) Drain(ctx context.Context) int { return s.drainOnce(ctx) }

// runOutbox — воркер очереди. На каждой реплике свой, безопасно: задания
// забираются через FOR UPDATE SKIP LOCKED.
func (s *Service) runOutbox(ctx context.Context) {
	ticker := time.NewTicker(s.tick)
	defer ticker.Stop()
	for {
		if n := s.drainOnce(ctx); n > 0 {
			// Работа есть — не ждём тик, добираем очередь.
			continue
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// drainOnce отправляет одну пачку и возвращает число обработанных заданий.
func (s *Service) drainOnce(ctx context.Context) int {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		s.log.Error("push: outbox tx", "err", err)
		return 0
	}
	defer tx.Rollback(ctx)

	type job struct {
		ID       int64
		UserID   string
		Kind     string
		Payload  []byte
		Attempts int
	}
	rows, err := tx.Query(ctx, `
		SELECT id, user_id, kind, payload, attempts
		FROM push_outbox
		WHERE sent_at IS NULL AND failed_at IS NULL AND next_at <= now()
		ORDER BY next_at
		LIMIT $1
		FOR UPDATE SKIP LOCKED`, outboxBatch)
	if err != nil {
		s.log.Error("push: outbox select", "err", err)
		return 0
	}
	jobs := []job{}
	for rows.Next() {
		var j job
		if err := rows.Scan(&j.ID, &j.UserID, &j.Kind, &j.Payload, &j.Attempts); err != nil {
			rows.Close()
			s.log.Error("push: outbox scan", "err", err)
			return 0
		}
		jobs = append(jobs, j)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		s.log.Error("push: outbox rows", "err", err)
		return 0
	}
	if len(jobs) == 0 {
		return 0
	}

	for _, j := range jobs {
		var p Payload
		if err := json.Unmarshal(j.Payload, &p); err != nil {
			s.finish(ctx, tx, j.ID, 0, fmt.Errorf("push: payload: %w", err))
			continue
		}
		msg, ok := render(j.Kind, p)
		if !ok {
			// Неизвестный вид: не отправляем и не копим.
			s.finish(ctx, tx, j.ID, 0, errors.New("push: неизвестный вид уведомления"))
			continue
		}
		devices, err := devicesOf(ctx, tx, j.UserID)
		if err != nil {
			s.finish(ctx, tx, j.ID, j.Attempts, err)
			continue
		}
		if len(devices) == 0 {
			// Устройств нет — доставлять некуда; задание считается отработанным.
			s.finish(ctx, tx, j.ID, 0, nil)
			continue
		}

		sendErr := s.sendToDevices(ctx, tx, devices, msg)
		s.finish(ctx, tx, j.ID, j.Attempts, sendErr)
	}

	if err := tx.Commit(ctx); err != nil {
		s.log.Error("push: outbox commit", "err", err)
		return 0
	}
	return len(jobs)
}

func (s *Service) sendToDevices(ctx context.Context, tx pgx.Tx, devices []Device, msg Message) error {
	byProvider := map[string][]string{}
	for _, d := range devices {
		byProvider[d.Provider] = append(byProvider[d.Provider], d.Token)
	}
	var errs []error
	for _, snd := range s.senders {
		tokens := byProvider[snd.Provider()]
		if len(tokens) == 0 {
			continue
		}
		dead, err := snd.Send(ctx, tokens, msg)
		if len(dead) > 0 {
			if revErr := s.store.revokeDead(ctx, snd.Provider(), dead); revErr != nil {
				s.log.Error("push: отзыв токена", "err", revErr)
			}
		}
		if err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// finish закрывает задание: успех, мягкий ретрай или окончательный отказ.
func (s *Service) finish(ctx context.Context, tx pgx.Tx, id int64, attempts int, sendErr error) {
	if sendErr == nil {
		if _, err := tx.Exec(ctx, `UPDATE push_outbox SET sent_at = now(), last_error = '' WHERE id = $1`, id); err != nil {
			s.log.Error("push: outbox mark sent", "err", err)
		}
		return
	}
	next := attempts + 1
	msg := truncate(sendErr.Error(), 500)
	if next >= outboxMaxTries {
		if _, err := tx.Exec(ctx, `
			UPDATE push_outbox SET failed_at = now(), attempts = $2, last_error = $3 WHERE id = $1`,
			id, next, msg); err != nil {
			s.log.Error("push: outbox mark failed", "err", err)
		}
		s.log.Error("push: задание окончательно не отправлено", "id", id, "err", sendErr)
		return
	}
	pause := backoff[len(backoff)-1]
	if next-1 < len(backoff) {
		pause = backoff[next-1]
	}
	if _, err := tx.Exec(ctx, `
		UPDATE push_outbox SET attempts = $2, next_at = now() + $3::interval, last_error = $4 WHERE id = $1`,
		id, next, fmt.Sprintf("%d seconds", int(pause.Seconds())), msg); err != nil {
		s.log.Error("push: outbox retry", "err", err)
	}
	s.log.Warn("push: повтор отправки", "id", id, "attempt", next, "err", sendErr)
}

// --- дедлайн «пора отдавать» ---

// runDeadlineScanner раз в полминуты ищет заказы в производстве, до окна
// выдачи которых меньше двух минут, и будит бариста. Дедуп ключа не даёт
// отправлять одно и то же на каждом тике.
func (s *Service) runDeadlineScanner(ctx context.Context) {
	ticker := time.NewTicker(scanInterval)
	defer ticker.Stop()
	for {
		if err := s.scanDeadlines(ctx); err != nil && ctx.Err() == nil {
			s.log.Warn("push: сканер дедлайнов", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (s *Service) scanDeadlines(ctx context.Context) error {
	if !s.enabled {
		return nil
	}
	rows, err := s.pool.Query(ctx, `
		SELECT o.id, o.order_number, o.point_id, COALESCE(p.title, ''), COALESCE(p.timezone, ''),
		       o.pickup_slot_start
		FROM orders o
		JOIN points p ON p.id = o.point_id
		WHERE o.status = 'in_production'
		  AND o.pickup_slot_start > now()
		  AND o.pickup_slot_start <= now() + $1::interval
		ORDER BY o.pickup_slot_start`,
		fmt.Sprintf("%d seconds", int(deadlineLookahead.Seconds())),
	)
	if err != nil {
		return fmt.Errorf("push: deadline query: %w", err)
	}
	type soon struct {
		Payload
	}
	list := []soon{}
	for rows.Next() {
		var it soon
		if err := rows.Scan(&it.OrderID, &it.Number, &it.PointID, &it.PointTitle, &it.Timezone, &it.SlotStart); err != nil {
			rows.Close()
			return fmt.Errorf("push: deadline scan: %w", err)
		}
		it.Status = "in_production"
		list = append(list, it)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}

	for _, it := range list {
		// Цели — бариста, которые сейчас на смене на этой точке.
		targets, err := s.baristasOnShift(ctx, it.PointID)
		if err != nil {
			s.log.Warn("push: бариста на смене", "err", err)
			continue
		}
		for _, userID := range targets {
			if err := s.Enqueue(ctx, s.pool, userID, KindDeadline,
				fmt.Sprintf("%s:%s:%s", KindDeadline, it.OrderID, userID), it.Payload); err != nil {
				s.log.Error("push: enqueue deadline", "err", err)
			}
		}
	}
	return nil
}

func (s *Service) baristasOnShift(ctx context.Context, pointID string) ([]string, error) {
	return onShiftBaristas(ctx, s.pool, pointID, s.now()), nil
}
