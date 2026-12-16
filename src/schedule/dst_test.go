package schedule_test

import (
	"context"
	"slices"
	"testing"
	"time"
	// Embeds the zone database in the test binary: time.LoadLocation then works without system zoneinfo
	// (Windows, minimal containers), so the DST tests run everywhere instead of skipping.
	_ "time/tzdata"

	"github.com/lynjsx/lyn-go/src/schedule"
)

// Ported from Lyn PHP's CI fixes, with the same cases: a cron schedule in a DST zone, checked minute by
// minute over four hours of real (UTC) time around each 2026 change in New York. PHP read the changes
// from a transition list that slim tzdata leaves empty for future years; Go compares UTC offsets of
// instants (time.Time.Zone), which needs only the zone's rules.
func TestCronAcrossDSTChangesMinuteByMinute(t *testing.T) {
	ny, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatalf("America/New_York: %v", err)
	}
	noop := func(context.Context) error { return nil }
	runs := func(expr, startUTC string, minutes int) []string {
		t.Helper()
		start, err := time.Parse("2006-01-02 15:04", startUTC)
		if err != nil {
			t.Fatal(err)
		}
		task := schedule.New().Call("dst", noop).Cron(expr).Timezone(ny)
		if err := task.Err(); err != nil {
			t.Fatal(err)
		}
		var out []string
		for i := 0; i < minutes; i++ {
			at := start.Add(time.Duration(i) * time.Minute)
			if task.IsDue(at) {
				out = append(out, at.In(ny).Format("15:04 MST"))
			}
		}
		return out
	}
	cases := []struct {
		name, expr, start string
		want              []string
	}{
		// 2026-11-01: 01:00-01:59 happens twice in New York (EDT, then EST)
		{"fall back: a 01:30 job runs once", "30 1 * * *", "2026-11-01 04:00", []string{"01:30 EDT"}},
		{"fall back: an hourly job runs every real hour", "0 * * * *", "2026-11-01 04:00",
			[]string{"00:00 EDT", "01:00 EDT", "01:00 EST", "02:00 EST"}},
		// 2026-03-08: 02:00-02:59 doesn't exist in New York
		{"spring forward: a 02:30 job runs at 03:00", "30 2 * * *", "2026-03-08 05:00", []string{"03:00 EDT"}},
		{"spring forward: a job after the gap is unaffected", "15 3 * * *", "2026-03-08 05:00", []string{"03:15 EDT"}},
	}
	for _, c := range cases {
		if got := runs(c.expr, c.start, 240); !slices.Equal(got, c.want) {
			t.Errorf("%s (%q from %s UTC): ran at %v, want %v", c.name, c.expr, c.start, got, c.want)
		}
	}

	// Through DailyAt and Timezone, as applications use it
	task := schedule.New().Call("daily", noop).DailyAt("01:30").Timezone(ny)
	if !task.IsDue(time.Date(2026, 11, 1, 5, 30, 0, 0, time.UTC)) {
		t.Error("first 01:30 (EDT) should be due")
	}
	if task.IsDue(time.Date(2026, 11, 1, 6, 30, 0, 0, time.UTC)) {
		t.Error("repeated 01:30 (EST) should not be due")
	}
}
