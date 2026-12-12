package billing

import (
	"strings"
	"testing"
	"time"
)

func date(s string) time.Time {
	t, err := time.Parse("2006-01-02", s)
	if err != nil {
		panic(err)
	}
	return t
}

func TestNextPeriod(t *testing.T) {
	now := date("2026-12-12")
	cases := []struct {
		name      string
		paidUntil *time.Time
		trialEnds *time.Time
		wantStart string
		wantEnd   string
	}{
		{name: "с нуля", wantStart: "2026-12-12", wantEnd: "2027-01-11"},
		{name: "продление оплаты", paidUntil: ptr(date("2027-01-11")), wantStart: "2027-01-12", wantEnd: "2027-02-11"},
		{name: "после триала", trialEnds: ptr(time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)), wantStart: "2027-01-01", wantEnd: "2027-01-31"},
		{name: "просрочено — с сегодня", paidUntil: ptr(date("2026-11-01")), wantStart: "2026-12-12", wantEnd: "2027-01-11"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			start, end := NextPeriod(c.paidUntil, c.trialEnds, now)
			if got := start.Format("2006-01-02"); got != c.wantStart {
				t.Fatalf("start: %s, ждём %s", got, c.wantStart)
			}
			if got := end.Format("2006-01-02"); got != c.wantEnd {
				t.Fatalf("end: %s, ждём %s", got, c.wantEnd)
			}
		})
	}
}

func TestReminderKind(t *testing.T) {
	cases := map[int]string{
		8:  "",
		7:  "reminder_7",
		4:  "",
		3:  "reminder_daily",
		0:  "reminder_daily",
		-7: "reminder_daily",
		-8: "",
	}
	for days, want := range cases {
		if got := ReminderKind(days); got != want {
			t.Fatalf("ReminderKind(%d) = %q, ждём %q", days, got, want)
		}
	}
}

func TestServeCond(t *testing.T) {
	got := ServeCond("p")
	for _, want := range []string{"p.owner_id IS NULL", "p.paid_until", "p.trial_ends_at", "current_date - 7", "3 days"} {
		if !strings.Contains(got, want) {
			t.Fatalf("ServeCond не содержит %q: %s", want, got)
		}
	}
}

func ptr[T any](v T) *T { return &v }
