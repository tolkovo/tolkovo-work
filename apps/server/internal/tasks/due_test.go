package tasks

import (
	"testing"
	"time"
)

// Which notice a task due on 15.12 needs at the workspace's wall clock
// (ADR-0023): none before 09:00, «soon» from the day before, «overdue»
// from the day after, each once.
func TestDueNoticeFor(t *testing.T) {
	due := time.Date(2026, 12, 15, 0, 0, 0, 0, time.UTC)
	at := func(day, hour int) time.Time { return time.Date(2026, 12, day, hour, 0, 0, 0, time.UTC) }
	soon, overdue := dueNoticeSoon, dueNoticeOverdue
	for _, c := range []struct {
		name string
		now  time.Time
		last *string
		want string
	}{
		{"two days before", at(13, 12), nil, ""},
		{"the day before, at night", at(14, 8), nil, ""},
		{"the day before", at(14, 9), nil, NoticeDueSoon},
		{"the day itself", at(15, 18), nil, NoticeDueSoon},
		{"told soon already", at(15, 18), &soon, ""},
		{"the day after, at night", at(16, 3), &soon, ""},
		{"the day after", at(16, 9), &soon, NoticeOverdue},
		{"overdue, never told soon", at(20, 10), nil, NoticeOverdue},
		{"told overdue already", at(20, 10), &overdue, ""},
	} {
		kind, stored := dueNoticeFor(c.now, due, c.last)
		if kind != c.want {
			t.Errorf("%s: %q, want %q", c.name, kind, c.want)
		}
		if want := map[string]string{"": "", NoticeDueSoon: soon, NoticeOverdue: overdue}[c.want]; stored != want {
			t.Errorf("%s: stores %q, want %q", c.name, stored, want)
		}
	}
}
