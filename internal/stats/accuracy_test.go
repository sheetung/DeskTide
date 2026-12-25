//go:build windows

package stats

import (
	"testing"
	"time"
)

// seedMixture inserts a small multi-day dataset, including a cross-midnight
// session, through the same SplitSessionAcrossDays slice path the tracker
// sink uses.
func seedMixture(t *testing.T, loc *time.Location) *AppStore {
	t.Helper()
	at := time.Date(2026, 3, 11, 12, 0, 0, 0, loc)
	_, a := newQueryStore(t, loc, at)

	add := func(key string, start, end time.Time, typ string) {
		for _, sl := range SplitSessionAcrossDays(startEnd{start: start, end: end}, loc) {
			a.Record(key, key, "", 1, sl.start, sl.end, typ, sl.date)
		}
	}
	add("code.exe", time.Date(2026, 3, 9, 23, 50, 0, 0, loc), time.Date(2026, 3, 10, 0, 20, 0, 0, loc), "foreground_interactive")
	add("code.exe", time.Date(2026, 3, 10, 9, 0, 0, 0, loc), time.Date(2026, 3, 10, 9, 30, 0, 0, loc), "foreground_interactive")
	add("msedge.exe", time.Date(2026, 3, 10, 10, 0, 0, 0, loc), time.Date(2026, 3, 10, 12, 0, 0, 0, loc), "foreground_passive")
	add("spotify.exe", time.Date(2026, 3, 11, 0, 0, 0, 0, loc), time.Date(2026, 3, 11, 0, 5, 0, 0, loc), "foreground_interactive")
	add("code.exe", time.Date(2026, 3, 11, 23, 0, 0, 0, loc), time.Date(2026, 3, 11, 23, 59, 0, 0, loc), "foreground_interactive")
	if err := a.Flush(); err != nil {
		t.Fatalf("flush: %v", err)
	}
	return a
}

// TestAccuracyCrossViewInvariants asserts that the three read models agree:
// the sum of per-day series == sum over app usage rows == sum over hourly
// buckets, per day and for the whole range. Any mismatch means one view
// double-counts or loses seconds.
func TestAccuracyCrossViewInvariants(t *testing.T) {
	loc := time.FixedZone("CST", 8*3600)
	a := seedMixture(t, loc)
	r := StatsRange{From: "2026-03-09", To: "2026-03-11"}

	daily, err := a.DailySeries(r)
	if err != nil {
		t.Fatalf("daily: %v", err)
	}
	usage, err := a.UsageRange(r)
	if err != nil {
		t.Fatalf("usage: %v", err)
	}

	var dailyFG, dailyInter, dailyPassive, dailySessions int64
	for _, d := range daily {
		dailyFG += d.ForegroundSecs
		dailyInter += d.InteractiveSecs
		dailyPassive += d.PassiveSecs
		dailySessions += int64(d.Sessions)
	}
	var usageFG, usageInter, usagePassive, usageSessions int64
	for _, u := range usage {
		usageFG += u.ForegroundSecs
		usageInter += u.InteractiveSecs
		usagePassive += u.PassiveSecs
		usageSessions += int64(u.Sessions)
	}
	if dailyFG != usageFG || dailyInter != usageInter || dailyPassive != usagePassive {
		t.Fatalf("range totals differ: daily=%d/%d/%d usage=%d/%d/%d",
			dailyFG, dailyInter, dailyPassive, usageFG, usageInter, usagePassive)
	}
	if dailySessions != usageSessions {
		t.Fatalf("session sums differ: daily=%d usage=%d", dailySessions, usageSessions)
	}

	// Per day: daily.Foreground == sum(usage for that single day) == sum(hourly buckets).
	var hourlyFG int64
	for _, d := range daily {
		dayUsage, err := a.UsageRange(StatsRange{From: d.Date, To: d.Date})
		if err != nil {
			t.Fatalf("day usage %s: %v", d.Date, err)
		}
		var ufg int64
		for _, u := range dayUsage {
			ufg += u.ForegroundSecs
		}
		if ufg != d.ForegroundSecs {
			t.Errorf("%s: daily=%d usage=%d", d.Date, d.ForegroundSecs, ufg)
		}
		hours, err := a.HourlyBreakdown(d.Date)
		if err != nil {
			t.Fatalf("hourly %s: %v", d.Date, err)
		}
		var hfg int64
		for _, h := range hours {
			hfg += h.ForegroundSecs
		}
		if hfg != d.ForegroundSecs {
			t.Errorf("%s: hourly=%d daily=%d", d.Date, hfg, d.ForegroundSecs)
		}
		hourlyFG += hfg
	}
	if hourlyFG != dailyFG {
		t.Fatalf("hourly sum=%d daily sum=%d", hourlyFG, dailyFG)
	}

	// And the period total should reflect the seeded durations.
	// 03-09: 10m; 03-10: 20m + 30m + 2h = 170m; 03-11: 5m + 59m = 64m
	// total = 10 + 170 + 64 = 244m = 14640s.
	if dailyFG != 14640 {
		t.Fatalf("seeded total = %d, want 14640", dailyFG)
	}
}

// TestAccuracyUsageRowConsistency: foreground_seconds == interactive + passive,
// first_seen <= last_seen, and per-app sums add up to the range total.
func TestAccuracyUsageRowConsistency(t *testing.T) {
	loc := time.FixedZone("CST", 8*3600)
	a := seedMixture(t, loc)
	rows, err := a.UsageRange(StatsRange{From: "2026-03-09", To: "2026-03-11"})
	if err != nil {
		t.Fatalf("usage: %v", err)
	}
	var sum int64
	for _, r := range rows {
		if r.ForegroundSecs != r.InteractiveSecs+r.PassiveSecs {
			t.Errorf("%s: foreground %d != inter %d + passive %d", r.AppKey, r.ForegroundSecs, r.InteractiveSecs, r.PassiveSecs)
		}
		if r.Sessions < 1 {
			t.Errorf("%s: sessions=%d", r.AppKey, r.Sessions)
		}
		fs, e1 := parseTime(r.FirstSeen)
		ls, e2 := parseTime(r.LastSeen)
		if e1 != nil || e2 != nil || ls.Before(fs) {
			t.Errorf("%s: bad first/last seen %q %q", r.AppKey, r.FirstSeen, r.LastSeen)
		}
		sum += r.ForegroundSecs
	}
	if sum != 14640 {
		t.Fatalf("sum of usage rows = %d, want 14640", sum)
	}
	// Code is the only interactive app in the fixture; msedge is passive-only.
	for _, r := range rows {
		switch r.AppKey {
		case "msedge.exe":
			if r.ForegroundSecs != 7200 || r.PassiveSecs != 7200 || r.InteractiveSecs != 0 {
				t.Errorf("msedge = %+v", r)
			}
		case "code.exe":
			if r.InteractiveSecs != 600+1200+1800+3540 {
				t.Errorf("code interactive = %d, want 7140", r.InteractiveSecs)
			}
		}
	}
}

// TestAccuracyDSTFallBackHourly checks a 25-hour local day (US fall-back):
// hourly totals must equal the day total and the repeated hour must not be
// dropped or double-counted.
func TestAccuracyDSTFallBackHourly(t *testing.T) {
	loc, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Skipf("tz: %v", err)
	}
	at := time.Date(2026, 11, 2, 12, 0, 0, 0, loc)
	_, a := newQueryStore(t, loc, at)
	start := time.Date(2026, 11, 1, 0, 0, 0, 0, loc) // 25-hour day
	end := time.Date(2026, 11, 2, 0, 0, 0, 0, loc)
	if got := end.Sub(start); got != 25*time.Hour {
		t.Fatalf("sanity day length %s", got)
	}
	a.Record("code.exe", "Code", "", 1, start, end, "foreground_interactive")
	if err := a.Flush(); err != nil {
		t.Fatal(err)
	}
	h, err := a.HourlyBreakdown("2026-11-01")
	if err != nil {
		t.Fatal(err)
	}
	var sum int64
	for _, x := range h {
		sum += x.ForegroundSecs
	}
	t.Logf("hourly sum=%d want=%d; hour1=%+v hour2=%+v", sum, int64(25*3600), h[1], h[2])
	if sum != 25*3600 {
		t.Fatalf("hourly sum %d != %d", sum, 25*3600)
	}
}
