// Package billing — платный доступ к точке: два гейта, пробный месяц и
// ручные платежи.
//
// Оплата на сайте не реализуется. Владелец переводит деньги вручную (карта
// или счёт), пишет в комментарии код точки, а суперадмин подтверждает
// поступление во внутренней админке. Здесь живут общие правила: когда точка
// может работать, какой период оплачивает платёж и когда отправлять письма.
//
// Статус не хранится отдельным полем: он вычисляется из paid_until и
// trial_ends_at. Поэтому не нужен фоновый процесс, который «переключает»
// точки — достаточно дат.
package billing

import (
	"fmt"
	"time"
)

// PriceMinor — цена месяца за одну точку (1 500 ₽). Оплата и триал считаются
// по точке, а не по владельцу: три точки = три оплаты.
const PriceMinor int64 = 150000

const (
	// TrialDays — длительность пробного месяца.
	TrialDays = 30
	// PaidGraceDays — сколько дней после paid_until точка ещё работает.
	PaidGraceDays = 7
	// TrialGraceDays — сколько дней после конца триала точка ещё работает.
	TrialGraceDays = 3
)

// Статусы точки для кабинета и внутренней админки.
const (
	StatusFree      = "free"      // seed-точка без владельца, биллингу не подлежит
	StatusActive    = "active"    // paid_until в будущем
	StatusTrial     = "trial"     // идёт пробный месяц
	StatusGrace     = "grace"     // период кончился, но грейс ещё не истёк
	StatusSuspended = "suspended" // точка не работает для гостей
)

// ServeCond — SQL-условие «точка может принимать гостей». Одно и то же
// выражение применяется в списке точек и при создании заказа: если проверять
// только видимость, заказ всё равно можно создать по прямой ссылке.
//
// Грейс: оплата + 7 дней, триал + 3 дня. Seed-точки без владельца — free.
func ServeCond(alias string) string {
	return fmt.Sprintf(
		"(%[1]s.owner_id IS NULL"+
			" OR (%[1]s.paid_until IS NOT NULL AND %[1]s.paid_until >= current_date - %[2]d)"+
			" OR (%[1]s.trial_ends_at IS NOT NULL AND %[1]s.trial_ends_at > now() - interval '%[3]d days'))",
		alias, PaidGraceDays, TrialGraceDays)
}

// PointBilling — состояние точки для кабинета владельца и админки.
type PointBilling struct {
	ID                 string `json:"id"`
	Title              string `json:"title"`
	PaymentCode        string `json:"payment_code"`
	VerificationStatus string `json:"verification_status"`
	PaidUntil          string `json:"paid_until,omitempty"`
	TrialEndsAt        string `json:"trial_ends_at,omitempty"`
	TrialUsed          bool   `json:"trial_used"`
	Status             string `json:"status"`
	DaysLeft           int    `json:"days_left"`
	AmountMinor        int64  `json:"amount_minor"`
}

// StatusExpr — SQL-выражение статуса точки (alias — points).
func StatusExpr(alias string) string {
	return fmt.Sprintf(`CASE
		WHEN %[1]s.owner_id IS NULL THEN 'free'
		WHEN %[1]s.paid_until IS NOT NULL AND %[1]s.paid_until >= current_date THEN 'active'
		WHEN %[1]s.trial_ends_at IS NOT NULL AND %[1]s.trial_ends_at > now() THEN 'trial'
		WHEN %[1]s.trial_ends_at IS NOT NULL AND %[1]s.trial_ends_at > now() - interval '3 days' THEN 'grace'
		WHEN %[1]s.paid_until IS NOT NULL AND %[1]s.paid_until >= current_date - 7 THEN 'grace'
		ELSE 'suspended'
	END`, alias)
}

// DaysLeftExpr — сколько дней осталось до конца текущего периода.
func DaysLeftExpr(alias string) string {
	return fmt.Sprintf(`CASE
		WHEN %[1]s.paid_until IS NOT NULL AND %[1]s.paid_until >= current_date THEN (%[1]s.paid_until - current_date)
		WHEN %[1]s.trial_ends_at IS NOT NULL THEN (%[1]s.trial_ends_at::date - current_date)
		WHEN %[1]s.paid_until IS NOT NULL THEN (%[1]s.paid_until - current_date)
		ELSE 0
	END`, alias)
}

// PointColumns — SELECT-выражения для PointBilling. Ожидает таблицу points p.
// Статус и остаток дней считает Postgres: так кабинет, админка и письма
// смотрят на одни и те же даты и не расходятся в часовых поясах.
func PointColumns(alias string) string {
	return fmt.Sprintf(`%[1]s.id, %[1]s.title, %[1]s.payment_code, %[1]s.verification_status,
	COALESCE(%[1]s.paid_until::text, ''),
	COALESCE(to_char(%[1]s.trial_ends_at, 'YYYY-MM-DD'), ''),
	EXISTS (SELECT 1 FROM billing_trials bt WHERE bt.point_id = %[1]s.id),
	%s, %s`, alias, StatusExpr(alias), DaysLeftExpr(alias))
}

type rowScanner interface {
	Scan(dest ...any) error
}

// ScanPointBilling читает строку, выбранную с PointColumns.
func ScanPointBilling(row rowScanner) (PointBilling, error) {
	var p PointBilling
	if err := row.Scan(&p.ID, &p.Title, &p.PaymentCode, &p.VerificationStatus,
		&p.PaidUntil, &p.TrialEndsAt, &p.TrialUsed, &p.Status, &p.DaysLeft); err != nil {
		return PointBilling{}, err
	}
	p.AmountMinor = PriceMinor
	return p, nil
}

// NextPeriod — какой период оплачивает новый платёж. Месяц начинается на
// следующий день после уже оплаченного (или после триала), иначе — сегодня.
// Сумма всегда ровно PriceMinor: никаких «случайных копеек».
func NextPeriod(paidUntil, trialEndsAt *time.Time, now time.Time) (start, end time.Time) {
	today := dateOnly(now)
	switch {
	case paidUntil != nil && !paidUntil.Before(today):
		start = paidUntil.AddDate(0, 0, 1)
	case trialEndsAt != nil && trialEndsAt.After(now):
		start = dateOnly(trialEndsAt.UTC()).AddDate(0, 0, 1)
		if start.Before(today) {
			start = today
		}
	default:
		start = today
	}
	return start, start.AddDate(0, 1, -1)
}

// EffectiveEnd — когда заканчивается текущий оплаченный отрезок. Для писем
// важнее триал, пока он идёт: после него начнётся платный период.
func EffectiveEnd(paidUntil, trialEndsAt *time.Time, now time.Time) (time.Time, bool) {
	switch {
	case trialEndsAt != nil && trialEndsAt.After(now):
		return dateOnly(trialEndsAt.UTC()), true
	case paidUntil != nil:
		return dateOnly(paidUntil.UTC()), true
	case trialEndsAt != nil:
		return dateOnly(trialEndsAt.UTC()), true
	default:
		return time.Time{}, false
	}
}

// ReminderKind — какое письмо отправить при таком остатке дней. Пустая строка —
// письмо не нужно. Разовое «за 7 дней» уходит один раз на период, дальше с
// −3 и до недели после окончания — ежедневно.
func ReminderKind(daysLeft int) string {
	if daysLeft == 7 {
		return "reminder_7"
	}
	if daysLeft <= 3 && daysLeft >= -PaidGraceDays {
		return "reminder_daily"
	}
	return ""
}

func dateOnly(t time.Time) time.Time {
	t = t.UTC()
	return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC)
}
