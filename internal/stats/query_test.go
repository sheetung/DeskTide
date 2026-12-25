//go:build windows

package stats

import (
	"path/filepath"
	"testing"
	"time"
)

// newQueryStore opens a throwaway DB and pins the AppStore's clock/zone so
// midnight-sensitive assertions are deterministic on any host timezone.
func newQueryStore(t *testing.T, loc *time.Location, at time.Time) (*Store, *AppStore) {
	t.Helper()
	store, _, err := Open(filepath.Join(t.TempDir(), "query.db"))
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	appStore := NewAppStore(store)
	appStore.now = func() time.Time { return at.In(loc) }
	return store, appStore
}

// TestCrossMidnightSessionIsSplitAcrossDays records one session from 23:50 to
// 00:20 the next day through the same split the tracker sink performs and
// expects 10 minutes on day one, 20 minutes on day two in summaries, usage,
// daily series and hourly buckets.
func TestCrossMidnightSessionIsSplitAcrossDays(t *testing.T) {
	loc := time.FixedZone("CST", 8*3600)
	at := time.Date(2026, 3, 10, 9, 0, 0, 0, loc)
	_, appStore := newQueryStore(t, loc, at)

	start := time.Date(2026, 3, 9, 23, 50, 0, 0, loc)
	end := time.Date(2026, 3, 10, 0, 20, 0, 0, loc)
	for _, sl := range SplitSessionAcrossDays(startEnd{start: start, end: end}, loc) {
		appStore.Record("code.exe", "Visual Studio Code", `C:\code.exe`, 42, sl.start, sl.end, "foreground_interactive", sl.date)
	}
	if err := appStore.Flush(); err != nil {
		t.Fatalf("flush: %v", err)
	}

	// Raw summary rows: one per day, with the right day-specific seconds.
	rows, err := appStore.store.db.Query(`
		SELECT date, foreground_seconds, interactive_seconds, session_count
		FROM application_daily_summary ORDER BY date`)
	if err != nil {
		t.Fatalf("summary rows: %v", err)
	}
	got := map[string][3]int64{}
	for rows.Next() {
		var date string
		var f, i int64
		var c int64
		if err := rows.Scan(&date, &f, &i, &c); err != nil {
			t.Fatalf("scan summary: %v", err)
		}
		got[date] = [3]int64{f, i, c}
	}
	rows.Close()
	if got["2026-03-09"] != [3]int64{600, 600, 1} {
		t.Fatalf("day one summary = %+v, want {600 600 1}", got["2026-03-09"])
	}
	if got["2026-03-10"] != [3]int64{1200, 1200, 1} {
		t.Fatalf("day two summary = %+v, want {1200 1200 1}", got["2026-03-10"])
	}

	usage9, err := appStore.Usage("2026-03-09")
	if err != nil || len(usage9) != 1 {
		t.Fatalf("usage day one: %+v err=%v", usage9, err)
	}
	if usage9[0].ForegroundSecs != 600 || usage9[0].InteractiveSecs != 600 || usage9[0].Sessions != 1 {
		t.Fatalf("usage day one = %+v", usage9[0])
	}
	usage10, err := appStore.Usage("2026-03-10")
	if err != nil || len(usage10) != 1 {
		t.Fatalf("usage day two: %+v err=%v", usage10, err)
	}
	if usage10[0].ForegroundSecs != 1200 || usage10[0].Sessions != 1 {
		t.Fatalf("usage day two = %+v", usage10[0])
	}

	series, err := appStore.DailySeries(StatsRange{From: "2026-03-09", To: "2026-03-10"})
	if err != nil || len(series) != 2 {
		t.Fatalf("daily series: %+v err=%v", series, err)
	}
	if series[0].ForegroundSecs != 600 || series[1].ForegroundSecs != 1200 {
		t.Fatalf("series totals = %+v / %+v", series[0], series[1])
	}

	// A range overlapping both stored slices must sum them to the full 30m.
	// Each midnight slice is its own row (the tracker sink splits first), so
	// the two slices add up to 1800s across the range.
	ranged, err := appStore.UsageRange(StatsRange{From: "2026-03-09", To: "2026-03-10"})
	if err != nil || len(ranged) != 1 || ranged[0].ForegroundSecs != 1800 || ranged[0].Sessions != 2 {
		t.Fatalf("ranged usage = %+v err=%v", ranged, err)
	}

	// Hourly buckets clip the 23:50-00:20 session to 23:00 on day one (10m)
	// and 00:00 on day two (20m), not to its start hour alone.
	hours9, err := appStore.HourlyBreakdown("2026-03-09")
	if err != nil || len(hours9) != 24 {
		t.Fatalf("hourly day one: len=%d err=%v", len(hours9), err)
	}
	if hours9[23].ForegroundSecs != 600 || hours9[23].Sessions != 1 {
		t.Fatalf("hour 23 day one = %+v", hours9[23])
	}
	hours10, err := appStore.HourlyBreakdown("2026-03-10")
	if err != nil {
		t.Fatalf("hourly day two: %v", err)
	}
	if hours10[0].ForegroundSecs != 1200 || hours10[0].Sessions != 1 {
		t.Fatalf("hour 00 day two = %+v", hours10[0])
	}
}

// TestTimelineClipsCrossMidnightSession checks the timeline query window
// overlaps the previous day and renders the visible part as 00:00..00:20.
func TestTimelineClipsCrossMidnightSession(t *testing.T) {
	loc := time.FixedZone("CST", 8*3600)
	at := time.Date(2026, 3, 10, 9, 0, 0, 0, loc)
	_, appStore := newQueryStore(t, loc, at)

	start := time.Date(2026, 3, 9, 23, 50, 0, 0, loc)
	end := time.Date(2026, 3, 10, 0, 20, 0, 0, loc)
	appStore.Record("code.exe", "VS Code", "", 1, start, end, "foreground_interactive")
	if err := appStore.Flush(); err != nil {
		t.Fatalf("flush: %v", err)
	}

	nextDay, err := appStore.Timeline("2026-03-10", 5*time.Minute)
	if err != nil || len(nextDay) != 1 {
		t.Fatalf("timeline day two: %+v err=%v", nextDay, err)
	}
	if nextDay[0].Start != "00:00" || nextDay[0].End != "00:20" || nextDay[0].AppKey != "code.exe" {
		t.Fatalf("timeline day two entry = %+v", nextDay[0])
	}
	prevDay, err := appStore.Timeline("2026-03-09", 5*time.Minute)
	if err != nil || len(prevDay) != 1 {
		t.Fatalf("timeline day one: %+v err=%v", prevDay, err)
	}
	if prevDay[0].Start != "23:50" || prevDay[0].End != "24:00" {
		t.Fatalf("timeline day one entry = %+v", prevDay[0])
	}
}

// TestLegacyRowWithoutLocalDateIsVisibleToQueries simulates a pre-v3 row with
// an empty local_date. Overlap-window queries must still find it.
func TestLegacyRowWithoutLocalDateIsVisibleToQueries(t *testing.T) {
	loc := time.FixedZone("CST", 8*3600)
	at := time.Date(2026, 3, 10, 9, 0, 0, 0, loc)
	store, appStore := newQueryStore(t, loc, at)

	if _, err := store.db.Exec(`INSERT INTO applications (app_key, name) VALUES ('legacy.exe', 'Legacy')`); err != nil {
		t.Fatalf("insert app: %v", err)
	}
	start := time.Date(2026, 3, 9, 23, 55, 0, 0, loc)
	end := time.Date(2026, 3, 10, 0, 15, 0, 0, loc)
	if _, err := store.db.Exec(`
		INSERT INTO application_sessions (application_id, pid, started_at, ended_at, duration_ms, activity_type, source, local_date)
		VALUES (1, 7, ?, ?, 1200000, 'foreground_interactive', 'win_event', '')
	`, formatTime(start), formatTime(end)); err != nil {
		t.Fatalf("insert legacy session: %v", err)
	}

	usage, err := appStore.UsageRange(StatsRange{From: "2026-03-10", To: "2026-03-10"})
	if err != nil || len(usage) != 1 || usage[0].ForegroundSecs != 900 {
		t.Fatalf("legacy usage = %+v err=%v", usage, err)
	}
	series, err := appStore.DailySeries(StatsRange{From: "2026-03-09", To: "2026-03-10"})
	if err != nil || len(series) != 2 || series[0].ForegroundSecs != 300 || series[1].ForegroundSecs != 900 {
		t.Fatalf("legacy series = %+v err=%v", series, err)
	}
	tl, err := appStore.Timeline("2026-03-10", 5*time.Minute)
	if err != nil || len(tl) != 1 || tl[0].Start != "00:00" || tl[0].End != "00:15" {
		t.Fatalf("legacy timeline = %+v err=%v", tl, err)
	}
}

// TestDailySeriesFillsZeroDaysAndValidatesRanges covers empty ranges, gaps,
// and invalid input.
func TestDailySeriesFillsZeroDaysAndValidatesRanges(t *testing.T) {
	loc := time.FixedZone("CST", 8*3600)
	at := time.Date(2026, 3, 12, 9, 0, 0, 0, loc)
	_, appStore := newQueryStore(t, loc, at)

	day := time.Date(2026, 3, 11, 10, 0, 0, 0, loc)
	appStore.Record("code.exe", "VS Code", "", 1, day, day.Add(45*time.Minute), "foreground_interactive")
	if err := appStore.Flush(); err != nil {
		t.Fatalf("flush: %v", err)
	}

	// Empty leading/trailing days stay present with zero values.
	series, err := appStore.DailySeries(StatsRange{From: "2026-03-10", To: "2026-03-12"})
	if err != nil || len(series) != 3 {
		t.Fatalf("series shape: %+v err=%v", series, err)
	}
	if series[0].Date != "2026-03-10" || series[0].ForegroundSecs != 0 {
		t.Fatalf("leading empty day = %+v", series[0])
	}
	if series[1].Date != "2026-03-11" || series[1].ForegroundSecs != 2700 || series[1].InteractiveSecs != 2700 || series[1].Sessions != 1 {
		t.Fatalf("filled day = %+v", series[1])
	}
	if series[2].ForegroundSecs != 0 {
		t.Fatalf("trailing empty day = %+v", series[2])
	}

	// Empty store range: every day zero, no error.
	empty, err := appStore.UsageRange(StatsRange{From: "2026-01-01", To: "2026-01-02"})
	if err != nil || len(empty) != 0 {
		t.Fatalf("empty range = %+v err=%v", empty, err)
	}
	if h, err := appStore.HourlyBreakdown("2026-01-01"); err != nil || len(h) != 24 {
		t.Fatalf("empty hourly: len=%d err=%v", len(h), err)
	}

	// Invalid dates/ranges are rejected instead of silently returning data.
	for _, bad := range []StatsRange{
		{From: "2026-03-12", To: "2026-03-10"},
		{From: "not-a-date", To: "2026-03-10"},
		{From: "2026-03-10", To: "2026-13-01"},
	} {
		if _, err := appStore.DailySeries(bad); err == nil {
			t.Fatalf("range %+v should be rejected", bad)
		}
	}
}

// TestUsageRangeClipsPartialOverlapAndRanksApps exercises a multi-app range
// crossing a queried boundary: only the overlapping seconds count.
func TestUsageRangeClipsPartialOverlapAndRanksApps(t *testing.T) {
	loc := time.FixedZone("CST", 8*3600)
	at := time.Date(2026, 3, 12, 9, 0, 0, 0, loc)
	_, appStore := newQueryStore(t, loc, at)

	t0 := time.Date(2026, 3, 9, 23, 30, 0, 0, loc)
	appStore.Record("late.exe", "Late", "", 1, t0, t0.Add(60*time.Minute), "foreground_interactive")
	t1 := time.Date(2026, 3, 10, 9, 0, 0, 0, loc)
	appStore.Record("morning.exe", "Morning", "", 2, t1, t1.Add(30*time.Minute), "foreground_interactive")
	appStore.Record("video.exe", "Video", "", 3, t1.Add(2*time.Hour), t1.Add(2*time.Hour+20*time.Minute), "foreground_passive")
	if err := appStore.Flush(); err != nil {
		t.Fatalf("flush: %v", err)
	}

	usage, err := appStore.UsageRange(StatsRange{From: "2026-03-10", To: "2026-03-10"})
	if err != nil {
		t.Fatalf("usage: %v", err)
	}
	if len(usage) != 3 {
		t.Fatalf("expected 3 apps, got %+v", usage)
	}
	byKey := map[string]AppUsageRow{}
	for _, u := range usage {
		byKey[u.AppKey] = u
	}
	if byKey["late.exe"].ForegroundSecs != 1800 {
		t.Fatalf("late.exe clipped usage = %+v, want 1800", byKey["late.exe"])
	}
	if byKey["morning.exe"].ForegroundSecs != 1800 || byKey["video.exe"].PassiveSecs != 1200 || byKey["video.exe"].ForegroundSecs != 1200 {
		t.Fatalf("usage rows = %+v", usage)
	}
	// interactive foreground total (late 1800 + morning 1800) ranks above video.
	if usage[0].AppKey != "morning.exe" && usage[0].AppKey != "late.exe" {
		t.Fatalf("unexpected ranking: %+v", usage)
	}

	sessions, err := appStore.AppSessions("late.exe", StatsRange{From: "2026-03-10", To: "2026-03-10"}, 10)
	if err != nil || len(sessions) != 1 || sessions[0].Seconds != 1800 {
		t.Fatalf("app sessions = %+v err=%v", sessions, err)
	}
	if _, err := appStore.AppSessions("", StatsRange{From: "2026-03-10", To: "2026-03-10"}, 10); err == nil {
		t.Fatal("empty app_key must be rejected")
	}
}

// TestParseStatsRangeDefaultsAndValidation covers the API-facing parser.
func TestParseStatsRangeDefaultsAndValidation(t *testing.T) {
	loc := time.FixedZone("CST", 8*3600)

	now := time.Date(2026, 3, 10, 23, 59, 0, 0, loc)
	def, err := ParseStatsRange("", "", loc, now)
	if err != nil || def.From != "2026-03-10" || def.To != "2026-03-10" {
		t.Fatalf("default range = %+v err=%v", def, err)
	}
	// from-only is open-ended through today; to-only is a single day.
	fromOnly, err := ParseStatsRange("2026-03-07", "", loc, now)
	if err != nil || fromOnly.From != "2026-03-07" || fromOnly.To != "2026-03-10" {
		t.Fatalf("from-only range = %+v err=%v", fromOnly, err)
	}
	toOnly, err := ParseStatsRange("", "2026-03-07", loc, now)
	if err != nil || toOnly.From != "2026-03-07" || toOnly.To != "2026-03-07" {
		t.Fatalf("to-only range = %+v err=%v", toOnly, err)
	}
	if _, err := ParseStatsRange("2025-01-01", "2026-03-10", loc, now); err == nil {
		t.Fatal("range over MaxRangeDays must fail")
	}
	multi, err := ParseStatsRange("2026-03-01", "2026-03-10", loc, now)
	if err != nil || multi.From != "2026-03-01" || multi.To != "2026-03-10" {
		t.Fatalf("multi range = %+v err=%v", multi, err)
	}
	if _, err := ParseStatsRange("2026-03-10", "2026-03-01", loc, now); err == nil {
		t.Fatal("reversed range must fail")
	}
	if _, err := ParseStatsRange("2026-02-30", "2026-03-01", loc, now); err == nil {
		t.Fatal("impossible date must fail")
	}
}

// TestDSTDayLength checks a 23-hour local day (spring forward) is bucketed by
// real overlap: the day totals stay exact and no time leaks between days.
func TestDSTDayLength(t *testing.T) {
	loc, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Skipf("timezone database unavailable: %v", err)
	}
	at := time.Date(2026, 3, 9, 12, 0, 0, 0, loc)
	_, appStore := newQueryStore(t, loc, at)

	// 2026-03-08 is the US spring-forward day: 02:00 does not exist.
	start := time.Date(2026, 3, 8, 0, 0, 0, 0, loc)
	end := time.Date(2026, 3, 9, 0, 0, 0, 0, loc)
	if got := end.Sub(start); got != 23*time.Hour {
		t.Fatalf("sanity: DST day length = %s, want 23h", got)
	}
	appStore.Record("dst.exe", "DST", "", 1, start, end, "foreground_interactive")
	if err := appStore.Flush(); err != nil {
		t.Fatalf("flush: %v", err)
	}

	series, err := appStore.DailySeries(StatsRange{From: "2026-03-08", To: "2026-03-09"})
	if err != nil || len(series) != 2 {
		t.Fatalf("series = %+v err=%v", series, err)
	}
	if series[0].ForegroundSecs != 23*3600 {
		t.Fatalf("DST day seconds = %d, want %d", series[0].ForegroundSecs, 23*3600)
	}
	if series[1].ForegroundSecs != 0 {
		t.Fatalf("following day must be zero, got %+v", series[1])
	}
	hours, err := appStore.HourlyBreakdown("2026-03-08")
	if err != nil {
		t.Fatalf("hourly: %v", err)
	}
	var sum int64
	for _, h := range hours {
		sum += h.ForegroundSecs
	}
	if sum != 23*3600 {
		t.Fatalf("hourly total = %d, want %d", sum, 23*3600)
	}
	if hours[2].ForegroundSecs != 0 {
		t.Fatalf("skipped hour 02 must be empty, got %+v", hours[2])
	}
	if hours[0].ForegroundSecs != 3600 || hours[23].ForegroundSecs != 3600 {
		t.Fatalf("edge hours = %+v / %+v", hours[0], hours[23])
	}
}

// TestPruneKeepsCutoverPartOfCrossMidnightSession ensures an old session that
// crosses the retention cutoff is trimmed, not deleted outright.
func TestPruneKeepsCutoverPartOfCrossMidnightSession(t *testing.T) {
	loc := time.FixedZone("CST", 8*3600)
	at := time.Date(2026, 3, 10, 12, 0, 0, 0, loc)
	_, appStore := newQueryStore(t, loc, at)

	// With retention 2 days the cutoff is 2026-03-08 00:00 local.
	start := time.Date(2026, 3, 7, 23, 50, 0, 0, loc)
	end := time.Date(2026, 3, 8, 0, 20, 0, 0, loc)
	appStore.Record("cross.exe", "Cross", "", 1, start, end, "foreground_interactive")
	if err := appStore.Flush(); err != nil {
		t.Fatalf("flush: %v", err)
	}

	if err := appStore.Prune(2); err != nil {
		t.Fatalf("prune: %v", err)
	}
	// The 20 minutes on 2026-03-08 must survive.
	usage, err := appStore.Usage("2026-03-08")
	if err != nil || len(usage) != 1 || usage[0].ForegroundSecs != 1200 {
		t.Fatalf("cutover day usage = %+v err=%v", usage, err)
	}
	// The 10 minutes on 2026-03-07 are older than retention and gone.
	old, err := appStore.Usage("2026-03-07")
	if err != nil || len(old) != 0 {
		t.Fatalf("pruned day usage = %+v err=%v", old, err)
	}
}

// TestFlushRebuildsSummaryFromDetail verifies the roll-up is derived from
// detail rows: after a manual summary corruption a flush of the same day
// restores the true totals.
func TestFlushRebuildsSummaryFromDetail(t *testing.T) {
	loc := time.FixedZone("CST", 8*3600)
	at := time.Date(2026, 3, 10, 9, 0, 0, 0, loc)
	store, appStore := newQueryStore(t, loc, at)
	start := time.Date(2026, 3, 10, 8, 0, 0, 0, loc)
	appStore.Record("code.exe", "VS Code", "", 1, start, start.Add(10*time.Minute), "foreground_interactive")
	if err := appStore.Flush(); err != nil {
		t.Fatalf("flush: %v", err)
	}
	if _, err := store.db.Exec(`UPDATE application_daily_summary SET foreground_seconds = 999999`); err != nil {
		t.Fatalf("corrupt summary: %v", err)
	}
	appStore.Record("code.exe", "VS Code", "", 1, start.Add(15*time.Minute), start.Add(25*time.Minute), "foreground_interactive")
	if err := appStore.Flush(); err != nil {
		t.Fatalf("second flush: %v", err)
	}
	usage, err := appStore.Usage("2026-03-10")
	if err != nil || len(usage) != 1 || usage[0].ForegroundSecs != 1200 {
		t.Fatalf("rebuilt usage = %+v err=%v", usage, err)
	}
}
