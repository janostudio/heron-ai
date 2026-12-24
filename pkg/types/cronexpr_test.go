package types

import (
	"strings"
	"testing"
	"time"
)

func TestParseCronExprRequiresSixFields(t *testing.T) {
	if _, err := ParseCronExpr("0 8 * * *"); err == nil || !strings.Contains(err.Error(), "6 fields") {
		t.Fatalf("five-field expression should be refused naming the required shape, got %v", err)
	}
	if _, err := ParseCronExpr("0 0 8 * * *"); err != nil {
		t.Fatalf("six-field expression should parse: %v", err)
	}
}

func TestParseCronExprNamesTheOffendingField(t *testing.T) {
	_, err := ParseCronExpr("0 0 25 * * *")
	if err == nil {
		t.Fatal("hour 25 should be refused")
	}
	if !strings.Contains(err.Error(), "时") || !strings.Contains(err.Error(), "field 3") {
		t.Fatalf("error should name field 3 (时), got %v", err)
	}
}

func TestCronScheduleNextDaily(t *testing.T) {
	sched, err := ParseCronExpr("0 0 8 * * *")
	if err != nil {
		t.Fatal(err)
	}
	after := time.Date(2026, 12, 21, 7, 59, 59, 0, time.UTC)
	got, ok := sched.Next(after)
	if !ok {
		t.Fatal("expected a next occurrence")
	}
	want := time.Date(2026, 12, 21, 8, 0, 0, 0, time.UTC)
	if !got.Equal(want) {
		t.Fatalf("next = %s, want %s", got, want)
	}
}

func TestCronScheduleNextSeconds(t *testing.T) {
	sched, err := ParseCronExpr("*/5 * * * * *")
	if err != nil {
		t.Fatal(err)
	}
	after := time.Date(2026, 12, 21, 12, 0, 1, 0, time.UTC)
	got, ok := sched.Next(after)
	if !ok {
		t.Fatal("expected a next occurrence")
	}
	want := time.Date(2026, 12, 21, 12, 0, 5, 0, time.UTC)
	if !got.Equal(want) {
		t.Fatalf("next = %s, want %s", got, want)
	}
}

func TestCronScheduleWeekdayList(t *testing.T) {
	sched, err := ParseCronExpr("0 30 9 * * 1,3")
	if err != nil {
		t.Fatal(err)
	}
	// 2026-12-21 is a Monday.
	after := time.Date(2026, 12, 21, 9, 0, 0, 0, time.UTC)
	got, ok := sched.Next(after)
	if !ok {
		t.Fatal("expected a next occurrence")
	}
	want := time.Date(2026, 12, 21, 9, 30, 0, 0, time.UTC)
	if !got.Equal(want) {
		t.Fatalf("next = %s, want %s", got, want)
	}
	// Next after Monday 09:30 is Wednesday 09:30, not Tuesday.
	got2, ok := sched.Next(want)
	if !ok {
		t.Fatal("expected a following occurrence")
	}
	if got2.Weekday() != time.Wednesday {
		t.Fatalf("second next = %s (%s), want Wednesday", got2, got2.Weekday())
	}
}

func TestCronScheduleSkipsImpossibleDate(t *testing.T) {
	sched, err := ParseCronExpr("0 0 0 30 2 *")
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := sched.Next(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)); ok {
		t.Fatal("30 February never exists; Next must report no occurrence")
	}
}

func TestCronSpecNextFireHonoursTimezone(t *testing.T) {
	spec := CronSpec{ID: "daily-review", Expr: "0 0 8 * * *", Timezone: "Asia/Shanghai", Prompt: "review"}
	after := time.Date(2026, 12, 21, 0, 0, 0, 0, time.UTC) // 08:00 in Shanghai
	got, ok := spec.NextFire(after)
	if !ok {
		t.Fatal("expected a next occurrence")
	}
	want := time.Date(2026, 12, 22, 0, 0, 0, 0, time.UTC)
	if !got.UTC().Equal(want) {
		t.Fatalf("next = %s, want %s", got.UTC(), want)
	}
}
