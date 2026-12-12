package billing

import (
	"context"
	"fmt"
	"html"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// Mailer — минимальный интерфейс отправки письма. Реализуется
// email.EWSSender; в тестах подставляется фейк.
type Mailer interface {
	Send(ctx context.Context, to, subject, html string) error
}

// Notifier раз в несколько часов смотрит даты точек и шлёт владельцу письма
// «оплатите». Расписание: одно письмо за 7 дней до окончания, затем
// ежедневно с −3 и до недели после окончания. После подтверждения оплаты
// период сдвигается, и рассылка останавливается сама.
type Notifier struct {
	pool       *pgxpool.Pool
	mail       Mailer
	cabinetURL string
	log        *slog.Logger
	now        func() time.Time
}

// NewNotifier собирает отправитель напоминаний. mail может быть nil —
// тогда Run ничего не делает (dev без почты).
func NewNotifier(pool *pgxpool.Pool, mail Mailer, cabinetURL string) *Notifier {
	return &Notifier{
		pool:       pool,
		mail:       mail,
		cabinetURL: cabinetURL,
		log:        slog.Default(),
		now:        time.Now,
	}
}

// Run — фоновая петля. Первый проход сразу при старте, дальше раз в 6 часов:
// дедуп по (точка, день, тип) не даёт отправить письмо дважды.
func (n *Notifier) Run(ctx context.Context) {
	if n == nil || n.mail == nil {
		return
	}
	n.Tick(ctx)
	ticker := time.NewTicker(6 * time.Hour)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			n.Tick(ctx)
		}
	}
}

type reminderPoint struct {
	id         string
	title      string
	code       string
	email      string
	paidUntil  string
	trialDate  string
	trialAlive bool
}

// Tick — один проход рассылки. Экспортирован для тестов.
func (n *Notifier) Tick(ctx context.Context) {
	now := n.now()
	rows, err := n.pool.Query(ctx, `
		SELECT p.id, p.title, p.payment_code, u.email::text,
		       COALESCE(p.paid_until::text, ''),
		       COALESCE(to_char(p.trial_ends_at, 'YYYY-MM-DD'), ''),
		       (p.trial_ends_at IS NOT NULL AND p.trial_ends_at > now())
		FROM points p
		JOIN users u ON u.id = p.owner_id
		WHERE p.deleted_at IS NULL AND p.verification_status = 'approved' AND p.is_active
		  AND (p.paid_until IS NOT NULL OR p.trial_ends_at IS NOT NULL)`)
	if err != nil {
		n.log.Error("billing: reminders query", "err", err)
		return
	}
	defer rows.Close()

	var points []reminderPoint
	for rows.Next() {
		var p reminderPoint
		if err := rows.Scan(&p.id, &p.title, &p.code, &p.email,
			&p.paidUntil, &p.trialDate, &p.trialAlive); err != nil {
			n.log.Error("billing: reminders scan", "err", err)
			return
		}
		points = append(points, p)
	}
	if err := rows.Err(); err != nil {
		n.log.Error("billing: reminders rows", "err", err)
		return
	}

	today := dateOnly(now)
	for _, p := range points {
		end, ok := p.endDate(now)
		if !ok {
			continue
		}
		daysLeft := int(end.Sub(today).Hours() / 24)
		kind := ReminderKind(daysLeft)
		if kind == "" {
			continue
		}
		// Разовое «за 7 дней» дедупим по дате окончания периода, ежедневное —
		// по дате отправки.
		day := today
		if kind == "reminder_7" {
			day = end
		}
		tag, err := n.pool.Exec(ctx, `
			INSERT INTO billing_notifications (point_id, day, kind)
			VALUES ($1, $2, $3) ON CONFLICT DO NOTHING`, p.id, day, kind)
		if err != nil {
			n.log.Error("billing: reminder dedup", "point", p.id, "err", err)
			continue
		}
		if tag.RowsAffected() == 0 {
			continue
		}
		if err := n.mail.Send(ctx, p.email,
			fmt.Sprintf("Точка «%s» не оплачена — coffeely", p.title),
			n.emailHTML(p, end)); err != nil {
			n.log.Error("billing: reminder send", "point", p.id, "err", err)
			// Не отправлено — снимаем отметку, следующий проход повторит.
			_, _ = n.pool.Exec(ctx,
				`DELETE FROM billing_notifications WHERE point_id = $1 AND day = $2 AND kind = $3`,
				p.id, day, kind)
		}
	}
}

func (p reminderPoint) endDate(now time.Time) (time.Time, bool) {
	paid := p.paidUntil
	trial := p.trialDate
	pd, _ := parseDate(paid)
	td, _ := parseDate(trial)
	if p.trialAlive && !td.IsZero() {
		return td, true
	}
	if !pd.IsZero() {
		return pd, true
	}
	if !td.IsZero() {
		return td, true
	}
	return time.Time{}, false
}

func (n *Notifier) emailHTML(p reminderPoint, end time.Time) string {
	date := end.Format("02.01.2006")
	link := ""
	if n.cabinetURL != "" {
		link = fmt.Sprintf(`<p style="margin:20px 0 0"><a href="%s" style="color:#8a5a2b">Открыть кабинет и оплатить</a></p>`,
			html.EscapeString(n.cabinetURL))
	}
	return fmt.Sprintf(`<!doctype html>
<html lang="ru"><body style="margin:0;padding:24px;background:#f6f1e7;font-family:-apple-system,Segoe UI,Roboto,Arial,sans-serif;color:#2b1d14">
  <div style="max-width:520px;margin:0 auto;background:#fffaf2;border-radius:16px;padding:28px">
    <p style="margin:0 0 8px;font-size:22px;font-weight:700">coffeely</p>
    <p style="margin:0 0 20px;font-size:14px;color:#6b5a4c">кофе к точному времени готовности</p>
    <p style="margin:0 0 12px;font-size:16px">Точка «%s» не оплачена.</p>
    <p style="margin:0 0 12px;font-size:15px">Код платежа: <strong>%s</strong>.<br>
       Оплатите <strong>1 500 ₽</strong> до %s, иначе точка перестанет отображаться в приложении как действующая.</p>
    <p style="margin:0;font-size:13px;color:#6b5a4c">В комментарии к переводу укажите код точки и месяц, например: %s %s.</p>
    %s
  </div>
</body></html>`, html.EscapeString(p.title), html.EscapeString(p.code), date,
		html.EscapeString(p.code), end.Format("2006-01"), link)
}

func parseDate(s string) (time.Time, error) {
	if s == "" {
		return time.Time{}, fmt.Errorf("empty date")
	}
	return time.Parse("2006-01-02", s[:10])
}
