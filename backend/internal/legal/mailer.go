package legal

import (
	"context"
	"encoding/json"
	"fmt"
	"html"
	"log/slog"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Mailer — минимальный интерфейс отправки письма. Реализуется
// email.EWSSender; в тестах подставляется фейк.
type Mailer interface {
	Send(ctx context.Context, to, subject, html string) error
}

const (
	mailBatch    = 10
	mailInterval = 30 * time.Second
)

// mailBackoff — паузы между попытками: письмо-подтверждение акцепта
// юридически значимое и должно дойти, даже если почта лежала долго (пароль
// ящика поменяли, Exchange был недоступен). После последней паузы (1 час)
// попытки продолжаются раз в час без ограничения их числа: задание не
// становится failed_at из-за серии ошибок отправки — только при битом
// payload. Так письмо уйдёт само, как только почта снова заработает.
var mailBackoff = []time.Duration{
	10 * time.Second, 30 * time.Second, 2 * time.Minute, 5 * time.Minute,
	15 * time.Minute, 30 * time.Minute, time.Hour,
}

// documentPaths — публичные страницы документов на сайте.
var documentPaths = map[string]string{
	"offer-guests": "/offer",
	"offer-owners": "/offer-owners",
	"privacy":      "/privacy",
}

// acceptanceEmailDoc — снимок принятого документа на момент акцепта. Всё,
// что попадёт в письмо, берётся отсюда: даже если документ потом изменится,
// письмо покажет ту редакцию и тот хеш, которые были приняты.
type acceptanceEmailDoc struct {
	Kind        string `json:"kind"`
	Title       string `json:"title"`
	Version     string `json:"version"`
	PublishedAt string `json:"published_at"`
	SHA256      string `json:"sha256"`
}

// acceptanceEmailPayload — содержимое задания legal_email_outbox.
type acceptanceEmailPayload struct {
	AcceptedAt string               `json:"accepted_at"`
	IP         string               `json:"ip"`
	UserAgent  string               `json:"user_agent"`
	Documents  []acceptanceEmailDoc `json:"documents"`
}

// MailQueue отправляет письма-подтверждения акцепта через outbox: задание
// пишется в той же транзакции, что и акцепт, а фоновая петля доставляет его
// с повторами. На каждой реплике свой воркер, безопасно: FOR UPDATE SKIP LOCKED.
type MailQueue struct {
	pool         *pgxpool.Pool
	mail         Mailer
	siteURL      string
	ownerSiteURL string
	log          *slog.Logger
	interval     time.Duration
}

// NewMailQueue собирает очередь писем об акцепте. mail может быть nil —
// тогда Run и Drain ничего не делают (dev без почты). ownerSiteURL — адрес
// кабинета владельца: оферта для владельцев доступна только там.
func NewMailQueue(pool *pgxpool.Pool, mail Mailer, siteURL, ownerSiteURL string) *MailQueue {
	return &MailQueue{
		pool:         pool,
		mail:         mail,
		siteURL:      strings.TrimRight(siteURL, "/"),
		ownerSiteURL: strings.TrimRight(ownerSiteURL, "/"),
		log:          slog.Default(),
		interval:     mailInterval,
	}
}

// Run — фоновая петля очереди. Первый проход сразу при старте: письма,
// накопленные за время недоступности почты, уйдут без ожидания тика.
func (q *MailQueue) Run(ctx context.Context) {
	if q == nil || q.mail == nil {
		return
	}
	ticker := time.NewTicker(q.interval)
	defer ticker.Stop()
	for {
		if n := q.Drain(ctx); n > 0 {
			continue // работа есть — не ждём тик, добираем очередь
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// Drain — синхронно прогнать очередь (тесты и ручной разбор «письма не уходят»).
func (q *MailQueue) Drain(ctx context.Context) int {
	if q == nil || q.mail == nil {
		return 0
	}
	return q.drainOnce(ctx)
}

func (q *MailQueue) drainOnce(ctx context.Context) int {
	tx, err := q.pool.Begin(ctx)
	if err != nil {
		q.log.Error("legal: email outbox tx", "err", err)
		return 0
	}
	defer tx.Rollback(ctx) //nolint:errcheck // rollback после commit — no-op

	type job struct {
		ID       int64
		To       string
		Payload  []byte
		Attempts int
	}
	rows, err := tx.Query(ctx, `
		SELECT id, to_email, payload, attempts
		FROM legal_email_outbox
		WHERE sent_at IS NULL AND failed_at IS NULL AND next_at <= now()
		ORDER BY id
		LIMIT $1
		FOR UPDATE SKIP LOCKED`, mailBatch)
	if err != nil {
		q.log.Error("legal: email outbox select", "err", err)
		return 0
	}
	jobs := make([]job, 0, mailBatch)
	for rows.Next() {
		var j job
		if err := rows.Scan(&j.ID, &j.To, &j.Payload, &j.Attempts); err != nil {
			rows.Close()
			q.log.Error("legal: email outbox scan", "err", err)
			return 0
		}
		jobs = append(jobs, j)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		q.log.Error("legal: email outbox rows", "err", err)
		return 0
	}
	if len(jobs) == 0 {
		return 0
	}

	for _, j := range jobs {
		subject, body, err := renderAcceptanceEmail(j.Payload, q.siteURL, q.ownerSiteURL)
		if err != nil {
			// Битое задание не отправить никогда — закрываем, чтобы не копить.
			q.finish(ctx, tx, j.ID, j.Attempts, fmt.Errorf("legal: email payload: %w", err), true)
			continue
		}
		q.finish(ctx, tx, j.ID, j.Attempts, q.mail.Send(ctx, j.To, subject, body), false)
	}

	if err := tx.Commit(ctx); err != nil {
		q.log.Error("legal: email outbox commit", "err", err)
		return 0
	}
	return len(jobs)
}

// finish закрывает задание: успех, мягкий ретрай или окончательный отказ.
// Ошибки отправки (сеть, Exchange, 401) не закрывают задание: оно остаётся
// pending и повторяется с backoff до 1 ч без ограничения числа попыток.
// failed_at ставится только при permanent (битый payload, который не
// отправить никогда).
func (q *MailQueue) finish(ctx context.Context, tx pgx.Tx, id int64, attempts int, sendErr error, permanent bool) {
	next := attempts + 1
	if sendErr == nil {
		if _, err := tx.Exec(ctx, `
			UPDATE legal_email_outbox SET sent_at = now(), attempts = $2, last_error = '' WHERE id = $1`,
			id, next); err != nil {
			q.log.Error("legal: email outbox mark sent", "err", err)
		}
		return
	}
	msg := truncateText(sendErr.Error(), 500)
	if permanent {
		if _, err := tx.Exec(ctx, `
			UPDATE legal_email_outbox SET failed_at = now(), attempts = $2, last_error = $3 WHERE id = $1`,
			id, next, msg); err != nil {
			q.log.Error("legal: email outbox mark failed", "err", err)
		}
		q.log.Error("legal: письмо об акцепте не отправлено", "id", id, "err", sendErr)
		return
	}
	pause := mailBackoff[len(mailBackoff)-1]
	if next-1 < len(mailBackoff) {
		pause = mailBackoff[next-1]
	}
	if _, err := tx.Exec(ctx, `
		UPDATE legal_email_outbox
		SET attempts = $2, next_at = now() + $3::interval, last_error = $4
		WHERE id = $1`,
		id, next, fmt.Sprintf("%d seconds", int(pause.Seconds())), msg); err != nil {
		q.log.Error("legal: email outbox retry", "err", err)
	}
	q.log.Warn("legal: повтор отправки письма об акцепте", "id", id, "attempt", next, "err", sendErr)
}

// renderAcceptanceEmail собирает письмо-подтверждение: какие документы, в
// какой редакции и с каким полным SHA-256 приняты, когда, с какого IP и
// клиента. Это копия события в почтовом ящике пользователя — вне нашего
// контроля, поэтому задним числом её не переписать.
func renderAcceptanceEmail(payload []byte, siteURL, ownerSiteURL string) (subject, body string, err error) {
	var p acceptanceEmailPayload
	if err := json.Unmarshal(payload, &p); err != nil {
		return "", "", err
	}
	if len(p.Documents) == 0 {
		return "", "", fmt.Errorf("пустой список документов")
	}
	siteURL = strings.TrimRight(siteURL, "/")
	ownerSiteURL = strings.TrimRight(ownerSiteURL, "/")

	msk := time.FixedZone("МСК", 3*60*60)
	when := p.AcceptedAt
	if t, err := time.Parse(time.RFC3339, p.AcceptedAt); err == nil {
		when = t.In(msk).Format("02.01.2006 15:04:05") + " (МСК)"
	}

	var docs strings.Builder
	for _, d := range p.Documents {
		link := ""
		if path, ok := documentPaths[d.Kind]; ok {
			// Оферта для владельцев не публикуется на основном сайте: ссылка
			// ведёт в кабинет владельца (документ откроется после входа).
			base := siteURL
			if OwnerOnly(d.Kind) && ownerSiteURL != "" {
				base = ownerSiteURL
			}
			if base != "" {
				link = fmt.Sprintf(`<p style="margin:4px 0 0;font-size:13px"><a href="%s%s" style="color:#8a5a2b">Открыть текст редакции</a></p>`,
					html.EscapeString(base), path)
			}
		}
		published := d.PublishedAt
		if t, err := time.Parse("2006-01-02", d.PublishedAt); err == nil {
			published = t.Format("02.01.2006")
		}
		docs.WriteString(fmt.Sprintf(`<div style="margin:0 0 14px;padding:12px 14px;background:#f6f1e7;border-radius:10px">
  <p style="margin:0;font-size:15px;font-weight:600">%s</p>
  <p style="margin:4px 0 0;font-size:13px;color:#6b5a4c">Редакция %s от %s</p>
  <p style="margin:6px 0 0;font-size:12px;color:#6b5a4c">SHA-256 текста:</p>
  <p style="margin:2px 0 0;font-size:11px;font-family:ui-monospace,Menlo,Consolas,monospace;word-break:break-all">%s</p>
  %s
</div>`,
			html.EscapeString(d.Title), html.EscapeString(d.Version), html.EscapeString(published),
			html.EscapeString(d.SHA256), link))
	}

	userAgent := p.UserAgent
	if userAgent == "" {
		userAgent = "—"
	}
	body = fmt.Sprintf(`<!doctype html>
<html lang="ru"><body style="margin:0;padding:24px;background:#f6f1e7;font-family:-apple-system,Segoe UI,Roboto,Arial,sans-serif;color:#2b1d14">
  <div style="max-width:560px;margin:0 auto;background:#fffaf2;border-radius:16px;padding:28px">
    <p style="margin:0 0 8px;font-size:22px;font-weight:700">coffeely</p>
    <p style="margin:0 0 20px;font-size:14px;color:#6b5a4c">кофе к точному времени готовности</p>
    <p style="margin:0 0 14px;font-size:16px;font-weight:600">Документы приняты</p>
    <p style="margin:0 0 14px;font-size:14px">Вы приняли следующие документы:</p>
    %s
    <p style="margin:14px 0 0;font-size:13px;color:#6b5a4c">Когда: %s<br>
       IP: %s<br>
       Устройство: %s</p>
    <p style="margin:18px 0 0;font-size:13px;color:#6b5a4c">Если вы не принимали эти документы, ответьте на это письмо и смените пароль в приложении.</p>
  </div>
</body></html>`,
		docs.String(), html.EscapeString(when), html.EscapeString(p.IP),
		html.EscapeString(truncateText(userAgent, 300)))

	subject = "coffeely: документы приняты"
	return subject, body, nil
}

func truncateText(s string, max int) string {
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max]) + "…"
}
