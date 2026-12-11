package push

import (
	"fmt"
	"strings"
	"time"
)

// render собирает текст уведомления из фактов события. Текст не хранится в
// outbox: формулировки меняются чаще, чем доставляются задания, и менять их
// задним числом без миграции — правильно.
func render(kind string, p Payload) (Message, bool) {
	when := slotTime(p)
	// В Google уходит только публичный номер заказа — он и так написан в шторке.
	// Внутренний UUID (order_id) остаётся в РФ: приложение по номеру само сходит
	// за деталями в GET /orders. Тег и collapse_key тоже собираются из номера,
	// иначе UUID утёк бы через них.
	data := map[string]string{
		"type":   kind,
		"status": p.Status,
	}
	msg := Message{
		Data: data,
		Tag:  tagFor(kind, p),
		TTL:  defaultTTL,
	}
	if p.Number > 0 {
		msg.Data["number"] = fmt.Sprintf("%d", p.Number)
	}

	switch kind {
	case KindNewOrder:
		msg.Title = fmt.Sprintf("Новый заказ №%d", p.Number)
		msg.Body = joinNonEmpty(itemsText(p.Items), "к "+when)
	case KindOrderReady:
		msg.Title = fmt.Sprintf("Заказ №%d готов", p.Number)
		body := "Заберите в течение 10 минут"
		if p.PointTitle != "" {
			body = p.PointTitle + " · " + body
		}
		msg.Body = body
	case KindCancelled:
		msg.Title = fmt.Sprintf("Заказ №%d отменён", p.Number)
		// Причина отмены — свободный текст баристы (до 500 символов). В тело
		// уведомления она не попадает: приложение покажет её из GET /orders.
		msg.Body = "Нажмите, чтобы посмотреть причину"
	case KindGuestCancel:
		msg.Title = fmt.Sprintf("Заказ №%d отменён гостем", p.Number)
		msg.Body = joinNonEmpty(p.PointTitle, "уберите из работы")
	case KindUtilized:
		msg.Title = fmt.Sprintf("Заказ №%d утилизирован", p.Number)
		msg.Body = "Вы не забрали заказ вовремя"
	case KindDeadline:
		msg.Title = fmt.Sprintf("Заказ №%d — 2 минуты", p.Number)
		msg.Body = joinNonEmpty(p.PointTitle, "пора отдавать, окно в "+when)
		// Дедлайн важнее прочих уведомлений по тому же заказу.
		msg.Tag = tagFor(KindDeadline, p)
	default:
		return Message{}, false
	}
	return msg, true
}

// slotTime — начало окна выдачи в таймзоне точки («к 12:15»).
func slotTime(p Payload) string {
	if p.SlotStart.IsZero() {
		return ""
	}
	loc := time.UTC
	if p.Timezone != "" {
		if l, err := time.LoadLocation(p.Timezone); err == nil {
			loc = l
		}
	}
	return p.SlotStart.In(loc).Format("15:04")
}

// itemsText — «1 позиция» / «3 позиции»: бариста по пушу понимает объём.
func itemsText(n int) string {
	if n <= 0 {
		return ""
	}
	word := "позиций"
	switch {
	case n%10 == 1 && n%100 != 11:
		word = "позиция"
	case n%10 >= 2 && n%10 <= 4 && (n%100 < 12 || n%100 > 14):
		word = "позиции"
	}
	return fmt.Sprintf("%d %s", n, word)
}

func joinNonEmpty(parts ...string) string {
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if strings.TrimSpace(p) != "" {
			out = append(out, strings.TrimSpace(p))
		}
	}
	return strings.Join(out, " · ")
}

// tagFor — ключ замены уведомлений по одному заказу. Внутренний id в тег не
// попадает: tag и collapse_key уходят в FCM вместе с остальным payload, поэтому
// собираются из публичного номера (он всё равно есть в тексте шторки).
func tagFor(kind string, p Payload) string {
	if p.Number > 0 {
		return fmt.Sprintf("%s_%d", kind, p.Number)
	}
	return kind
}
