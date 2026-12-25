//go:build windows

// Statistics read models. The application_sessions detail table is the source
// of truth; the daily summary is an incrementally maintained roll-up that is
// rebuilt over the same range whenever a session is added or removed.
package stats

import (
	"database/sql"
	"fmt"
	"sort"
	"time"
)

// StatsRange is an inclusive local-date range (YYYY-MM-DD). A single day is
// the degenerate range with From == To.
type StatsRange struct {
	From string `json:"from"`
	To   string `json:"to"`
}

// MaxRangeDays bounds an inclusive date range so a query can never allocate
// unbounded day buckets (from=1900&to=2100 would build 73k buckets).
const MaxRangeDays = 400

// ParseStatsRange validates an inclusive date range in loc. Defaults (today
// is evaluated at now):
//   - both empty: today only
//   - from only:  from .. today (inclusive, open-ended through today)
//   - to only:    to .. to (single day)
//   - both:       validated as given
//
// A range longer than MaxRangeDays is rejected.
func ParseStatsRange(from, to string, loc *time.Location, now time.Time) (StatsRange, error) {
	if loc == nil {
		loc = time.Local
	}
	today := now.In(loc).Format(dateLayout)
	switch {
	case from == "" && to == "":
		from, to = today, today
	case from == "":
		from = to
	case to == "":
		to = today
		if to < from {
			to = from
		}
	}
	start, err := time.ParseInLocation(dateLayout, from, loc)
	if err != nil {
		return StatsRange{}, fmt.Errorf("invalid from date: %q", from)
	}
	end, err := time.ParseInLocation(dateLayout, to, loc)
	if err != nil {
		return StatsRange{}, fmt.Errorf("invalid to date: %q", to)
	}
	if from > to {
		return StatsRange{}, fmt.Errorf("from %s is after to %s", from, to)
	}
	if int(end.Sub(start)/(24*time.Hour))+1 > MaxRangeDays {
		return StatsRange{}, fmt.Errorf("date range too large: max %d days", MaxRangeDays)
	}
	return StatsRange{From: from, To: to}, nil
}

// ValidateStatsRange checks a range without applying defaults.
func ValidateStatsRange(from, to string) error {
	_, err := ParseStatsRange(from, to, time.Local, time.Now())
	return err
}

// AppUsageRow is per-application usage over a date range. The JSON field
// names are the ones the desktop frontend already reads.
type AppUsageRow struct {
	AppKey          string `json:"app_key"`
	Name            string `json:"name"`
	ForegroundSecs  int64  `json:"foreground_seconds"`
	InteractiveSecs int64  `json:"interactive_seconds"`
	PassiveSecs     int64  `json:"passive_seconds"`
	Sessions        int    `json:"sessions"`
	BackgroundSecs  int64  `json:"background_seconds"`
	FirstSeen       string `json:"first_seen,omitempty"`
	LastSeen        string `json:"last_seen,omitempty"`
}

// DayUsage is one local day's usage totals across all applications.
type DayUsage struct {
	Date            string `json:"date"`
	ForegroundSecs  int64  `json:"foreground_seconds"`
	InteractiveSecs int64  `json:"interactive_seconds"`
	PassiveSecs     int64  `json:"passive_seconds"`
	BackgroundSecs  int64  `json:"background_seconds"`
	Sessions        int    `json:"sessions"`
}

// HourUsage is one local hour's usage totals across all applications.
type HourUsage struct {
	Hour            int   `json:"hour"`
	ForegroundSecs  int64 `json:"foreground_seconds"`
	InteractiveSecs int64 `json:"interactive_seconds"`
	PassiveSecs     int64 `json:"passive_seconds"`
	BackgroundSecs  int64 `json:"background_seconds"`
	Sessions        int   `json:"sessions"`
}

const dateLayout = "2006-01-02"

// sessionLocalDate picks the day a pending session slice belongs to. The
// local_date fixed by Record wins only when it still describes the interval;
// otherwise derive it from the slice start in the store timezone. Pre-v3
// rows have no local_date and fall back to the started_at date.
func sessionLocalDate(p pendingSession, loc *time.Location) string {
	startDay := p.start.In(loc).Format(dateLayout)
	if p.day == "" {
		return startDay
	}
	// Guard against callers that passed a day unrelated to the interval (for
	// example a cross-midnight record tagged with the previous day): the
	// attributed day must be one the slice actually overlaps.
	if b, e, err := dayWindow(p.day, loc); err == nil {
		if p.end.After(b) && p.start.Before(e) {
			return p.day
		}
	}
	return startDay
}

// dayWindow returns the [start, end) wall-clock bounds of a local date string
// in the given location. Both are absolute instants expressed in loc.
func dayWindow(day string, loc *time.Location) (time.Time, time.Time, error) {
	start, err := time.ParseInLocation(dateLayout, day, loc)
	if err != nil {
		return time.Time{}, time.Time{}, fmt.Errorf("invalid date %q: %w", day, err)
	}
	end := start.AddDate(0, 0, 1)
	return start, end, nil
}

// sessionDateForRange decides which local day label a session row should be
// stored with when it is spliced across a date range: the start day unless the
// row also covers part of the next day, in which case the row is anchored at
// the last day it actually overlaps.
func sessionDateForRange(start, end time.Time, loc *time.Location) string {
	if loc == nil {
		loc = time.Local
	}
	startDay := start.In(loc).Format(dateLayout)
	if !end.After(start) {
		return startDay
	}
	// Find the last local day the interval touches. Midnights at the end of a
	// DST day are still the boundary of the next date, so walking with
	// AddDate is safe here.
	last := end.In(loc).Add(-time.Nanosecond)
	return last.Format(dateLayout)
}

// SplitSessionAcrossDays cuts [start,end) at local midnights for loc and
// returns each slice with the local date it belongs to, clipped to the real
// wall-clock day bounds (DST-safe).
func SplitSessionAcrossDays(s startEnd, loc *time.Location) []daySlice {
	if loc == nil {
		loc = time.Local
	}
	if !s.end.After(s.start) {
		return nil
	}
	var out []daySlice
	cursor := s.start
	for cursor.Before(s.end) {
		local := cursor.In(loc)
		date := local.Format(dateLayout)
		_, next, err := dayWindow(date, loc)
		if err != nil || !next.After(cursor) {
			// Defensive: never loop forever on a malformed zone.
			break
		}
		end := s.end
		if end.After(next) {
			end = next
		}
		out = append(out, daySlice{date: date, start: cursor, end: end})
		cursor = end
	}
	return out
}

type daySlice struct {
	date       string
	start, end time.Time
}

// dayKeys lists every date in the inclusive range in ascending order.
func dayKeys(from, to string, loc *time.Location) ([]string, error) {
	start, err := time.ParseInLocation(dateLayout, from, loc)
	if err != nil {
		return nil, fmt.Errorf("invalid from date: %w", err)
	}
	end, err := time.ParseInLocation(dateLayout, to, loc)
	if err != nil {
		return nil, fmt.Errorf("invalid to date: %w", err)
	}
	if end.Before(start) {
		return nil, fmt.Errorf("from %s is after to %s", from, to)
	}
	var days []string
	for d := start; !d.After(end); d = d.AddDate(0, 0, 1) {
		days = append(days, d.Format(dateLayout))
	}
	return days, nil
}

// rangeWindow converts an inclusive date range into local-day bucket windows.
func rangeWindow(r StatsRange, loc *time.Location) ([]dayBucket, error) {
	days, err := dayKeys(r.From, r.To, loc)
	if err != nil {
		return nil, err
	}
	if len(days) > MaxRangeDays {
		return nil, fmt.Errorf("date range too large: %d days, max %d", len(days), MaxRangeDays)
	}
	buckets := make([]dayBucket, 0, len(days))
	for _, d := range days {
		start, end, err := dayWindow(d, loc)
		if err != nil {
			return nil, err
		}
		buckets = append(buckets, dayBucket{Date: d, Start: start, End: end})
	}
	return buckets, nil
}

type dayBucket struct {
	Date  string
	Start time.Time
	End   time.Time
}

// overlapMillis clips [s, e) to [lo, hi) and returns milliseconds. All
// aggregation is done in milliseconds and only converted to whole seconds
// once per output bucket (roundSeconds), so sub-second remainders are not
// silently truncated per slice.
func overlapMillis(s, e, lo, hi time.Time) int64 {
	start := s
	if start.Before(lo) {
		start = lo
	}
	end := e
	if end.After(hi) {
		end = hi
	}
	if !end.After(start) {
		return 0
	}
	return end.Sub(start).Milliseconds()
}

// roundSeconds converts an accumulated millisecond duration to whole seconds
// (round half up) at the boundary of an output bucket.
func roundSeconds(ms int64) int64 {
	if ms <= 0 {
		return 0
	}
	return (ms + 500) / 1000
}

// splitByDays divides a session across local-day buckets.
func splitByDays(s startEnd, buckets []dayBucket) map[string]int64 {
	out := make(map[string]int64, len(buckets))
	for _, b := range buckets {
		if ms := overlapMillis(s.start, s.end, b.Start, b.End); ms > 0 {
			out[b.Date] = roundSeconds(ms)
		}
	}
	return out
}

type startEnd struct {
	start time.Time
	end   time.Time
}

// overlapKind classifies a session's activity type for summary buckets.
func overlapKind(typ string) string {
	switch typ {
	case "foreground_interactive":
		return "interactive"
	case "foreground_passive":
		return "passive"
	case "background_media", "background_running":
		return "background"
	default:
		return "other"
	}
}

// rebuildSummaries regenerates application_daily_summary for every date in
// [from, to] from the detailed session rows. Called inside an existing
// transaction after session rows are inserted or deleted.
func rebuildSummariesTx(tx *sql.Tx, buckets []dayBucket) error {
	if len(buckets) == 0 {
		return nil
	}
	first := buckets[0].Date
	last := buckets[len(buckets)-1].Date

	if _, err := tx.Exec(`DELETE FROM application_daily_summary WHERE date >= ? AND date <= ?`, first, last); err != nil {
		return fmt.Errorf("reset daily summary: %w", err)
	}

	// Query sessions that overlap the whole span, then clip each row to each
	// day bucket. Rows written before v3 have an empty local_date, so the
	// overlap window is what makes them visible to the rebuild.
	spanStart := buckets[0].Start
	spanEnd := buckets[len(buckets)-1].End
	rows, err := tx.Query(`
		SELECT s.application_id, s.started_at, s.ended_at, s.activity_type
		FROM application_sessions s
		WHERE s.ended_at > ? AND s.started_at < ? AND s.activity_type IN (
			'foreground_interactive', 'foreground_passive', 'background_media', 'background_running'
		)
	`, formatTime(spanStart), formatTime(spanEnd))
	if err != nil {
		return fmt.Errorf("query sessions for summary rebuild: %w", err)
	}
	defer rows.Close()

	type agg struct {
		front, inter, passive, background int64
		sessions                          int
	}
	totals := map[string]map[int64]*agg{}

	for rows.Next() {
		var appID int64
		var rawStart, rawEnd, typ string
		if err := rows.Scan(&appID, &rawStart, &rawEnd, &typ); err != nil {
			return fmt.Errorf("scan session for summary rebuild: %w", err)
		}
		start, err := parseTime(rawStart)
		if err != nil {
			continue
		}
		end, err := parseTime(rawEnd)
		if err != nil || !end.After(start) {
			continue
		}
		kind := overlapKind(typ)
		if kind == "other" {
			continue
		}
		for _, b := range buckets {
			ms := overlapMillis(start, end, b.Start, b.End)
			if ms <= 0 {
				continue
			}
			day := totals[b.Date]
			if day == nil {
				day = make(map[int64]*agg)
				totals[b.Date] = day
			}
			a := day[appID]
			if a == nil {
				a = &agg{}
				day[appID] = a
			}
			switch kind {
			case "interactive":
				a.inter += ms
			case "passive":
				a.passive += ms
			case "background":
				a.background += ms
			}
			a.sessions++
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("iterate sessions for summary rebuild: %w", err)
	}

	for _, b := range buckets {
		day := totals[b.Date]
		if len(day) == 0 {
			continue
		}
		appIDs := make([]int64, 0, len(day))
		for id := range day {
			appIDs = append(appIDs, id)
		}
		sort.Slice(appIDs, func(i, j int) bool { return appIDs[i] < appIDs[j] })
		for _, appID := range appIDs {
			a := day[appID]
			inter := roundSeconds(a.inter)
			passive := roundSeconds(a.passive)
			if _, err := tx.Exec(`
				INSERT INTO application_daily_summary
					(date, application_id, foreground_seconds, interactive_seconds, passive_seconds, background_media_seconds, session_count)
				VALUES (?, ?, ?, ?, ?, ?, ?)
			`, b.Date, appID, inter+passive, inter, passive, roundSeconds(a.background), a.sessions); err != nil {
				return fmt.Errorf("insert rebuilt daily summary: %w", err)
			}
		}
	}
	return nil
}

// RebuildApplicationSummaries regenerates the daily roll-up over an inclusive
// date range. Useful after upgrading or when local_date changed for rows that
// were previously attributed to the wrong day by older builds.
func (a *AppStore) RebuildApplicationSummaries(from, to string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	store := a.store
	store.mu.Lock()
	defer store.mu.Unlock()

	buckets, err := rangeWindow(StatsRange{From: from, To: to}, a.loc())
	if err != nil {
		return err
	}
	tx, err := store.db.Begin()
	if err != nil {
		return fmt.Errorf("begin summary rebuild: %w", err)
	}
	defer rollback(tx)
	if err := rebuildSummariesTx(tx, buckets); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit summary rebuild: %w", err)
	}
	return nil
}

// UsageRange returns per-application usage aggregated over [from, to],
// clipped to each local midnight so a session that crosses midnight is
// attributed to the day(s) it actually ran in.
func (a *AppStore) UsageRange(r StatsRange) ([]AppUsageRow, error) {
	return a.usageRange(r, a.loc())
}

// usageRange is the testable core with an explicit timezone.
func (a *AppStore) usageRange(r StatsRange, loc *time.Location) ([]AppUsageRow, error) {
	loc = a.zone(loc)
	buckets, err := rangeWindow(r, loc)
	if err != nil {
		return nil, err
	}

	a.mu.Lock()
	defer a.mu.Unlock()
	a.store.mu.Lock()
	defer a.store.mu.Unlock()

	spanStart := buckets[0].Start
	spanEnd := buckets[len(buckets)-1].End

	rows, err := a.store.db.Query(`
		SELECT s.started_at, s.ended_at, s.activity_type, app.app_key, app.name
		FROM application_sessions s
		JOIN applications app ON app.id = s.application_id
		WHERE s.ended_at > ? AND s.started_at < ? AND s.activity_type IN (
			'foreground_interactive', 'foreground_passive', 'background_media', 'background_running'
		)
		ORDER BY s.started_at ASC
	`, formatTime(spanStart), formatTime(spanEnd))
	if err != nil {
		return nil, fmt.Errorf("query app usage range: %w", err)
	}
	defer rows.Close()

	byKey := map[string]*AppUsageRow{}
	msByKey := map[string]*[3]int64{} // per-app [interactive, passive, background] ms
	for rows.Next() {
		var rawStart, rawEnd, typ, key, name string
		if err := rows.Scan(&rawStart, &rawEnd, &typ, &key, &name); err != nil {
			return nil, fmt.Errorf("scan app usage range: %w", err)
		}
		start, err := parseTime(rawStart)
		if err != nil {
			continue
		}
		end, err := parseTime(rawEnd)
		if err != nil || !end.After(start) {
			continue
		}
		kind := overlapKind(typ)
		if kind == "other" {
			continue
		}
		ms := overlapMillis(start, end, spanStart, spanEnd)
		if ms <= 0 {
			continue
		}
		row := byKey[key]
		if row == nil {
			row = &AppUsageRow{AppKey: key, Name: name}
			byKey[key] = row
		}
		row.Sessions++
		acc := msByKey[key]
		if acc == nil {
			acc = &[3]int64{}
			msByKey[key] = acc
		}
		switch kind {
		case "interactive":
			acc[0] += ms
		case "passive":
			acc[1] += ms
		case "background":
			acc[2] += ms
		}
		// Derive first/last seen from clipped bounds (parsed instants, not
		// RFC3339 strings) so the reported span really falls in the range.
		seenStart := start
		if seenStart.Before(spanStart) {
			seenStart = spanStart
		}
		seenStart = minTime(seenStart, end)
		seenEnd := end
		if seenEnd.After(spanEnd) {
			seenEnd = spanEnd
		}
		seenEnd = maxTime(seenEnd, start)
		if row.FirstSeen == "" {
			row.FirstSeen = formatTime(seenStart)
		} else if prev, err := parseTime(row.FirstSeen); err == nil && seenStart.Before(prev) {
			row.FirstSeen = formatTime(seenStart)
		}
		if row.LastSeen == "" {
			row.LastSeen = formatTime(seenEnd)
		} else if prev, err := parseTime(row.LastSeen); err == nil && seenEnd.After(prev) {
			row.LastSeen = formatTime(seenEnd)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate app usage range: %w", err)
	}

	for key, row := range byKey {
		acc := msByKey[key]
		row.InteractiveSecs = roundSeconds(acc[0])
		row.PassiveSecs = roundSeconds(acc[1])
		row.ForegroundSecs = row.InteractiveSecs + row.PassiveSecs
		row.BackgroundSecs = roundSeconds(acc[2])
	}
	out := make([]AppUsageRow, 0, len(byKey))
	for _, row := range byKey {
		out = append(out, *row)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].ForegroundSecs != out[j].ForegroundSecs {
			return out[i].ForegroundSecs > out[j].ForegroundSecs
		}
		if out[i].BackgroundSecs != out[j].BackgroundSecs {
			return out[i].BackgroundSecs > out[j].BackgroundSecs
		}
		return out[i].AppKey < out[j].AppKey
	})
	return out, nil
}

// ParseStatsRangeFor validates a range using this store's clock and timezone.
// API handlers use it so "today" matches the same local zone as the queries.
func (a *AppStore) ParseStatsRangeFor(from, to string) (StatsRange, error) {
	return ParseStatsRange(from, to, a.loc(), a.now())
}

// Usage wraps UsageRange for the inclusive single day. It is kept for
// existing callers and tests that predate range queries.
func (a *AppStore) Usage(day string) ([]AppUsageRow, error) {
	return a.UsageRange(StatsRange{From: day, To: day})
}

// DailySeries returns one entry per local day in the inclusive range, in
// ascending date order. Days without any sessions are present with zeros so
// charts keep their x-axis gaps.
func (a *AppStore) DailySeries(r StatsRange) ([]DayUsage, error) {
	return a.dailySeries(r, a.loc())
}

func (a *AppStore) dailySeries(r StatsRange, loc *time.Location) ([]DayUsage, error) {
	loc = a.zone(loc)
	buckets, err := rangeWindow(r, loc)
	if err != nil {
		return nil, err
	}
	rows, err := a.sessionsInSpan(buckets)
	if err != nil {
		return nil, err
	}

	byDate := map[string]*DayUsage{}
	for _, b := range buckets {
		byDate[b.Date] = &DayUsage{Date: b.Date}
	}
	msByDate := map[string]*[3]int64{} // per-date [interactive, passive, background] ms
	for _, row := range rows {
		start, err := parseTime(row.start)
		if err != nil {
			continue
		}
		end, err := parseTime(row.end)
		if err != nil || !end.After(start) {
			continue
		}
		kind := overlapKind(row.typ)
		if kind == "other" {
			continue
		}
		for _, b := range buckets {
			ms := overlapMillis(start, end, b.Start, b.End)
			if ms <= 0 {
				continue
			}
			day := byDate[b.Date]
			day.Sessions++
			acc := msByDate[b.Date]
			if acc == nil {
				acc = &[3]int64{}
				msByDate[b.Date] = acc
			}
			switch kind {
			case "interactive":
				acc[0] += ms
			case "passive":
				acc[1] += ms
			case "background":
				acc[2] += ms
			}
		}
	}
	for date, day := range byDate {
		acc := msByDate[date]
		if acc == nil {
			continue
		}
		day.InteractiveSecs = roundSeconds(acc[0])
		day.PassiveSecs = roundSeconds(acc[1])
		day.ForegroundSecs = day.InteractiveSecs + day.PassiveSecs
		day.BackgroundSecs = roundSeconds(acc[2])
	}

	out := make([]DayUsage, 0, len(buckets))
	for _, b := range buckets {
		out = append(out, *byDate[b.Date])
	}
	return out, nil
}

type spanRow struct {
	start, end, typ string
	appID           int64
	key, name       string
}

func (a *AppStore) sessionsInSpan(buckets []dayBucket) ([]spanRow, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.store.mu.Lock()
	defer a.store.mu.Unlock()

	spanStart := buckets[0].Start
	spanEnd := buckets[len(buckets)-1].End
	rows, err := a.store.db.Query(`
		SELECT s.application_id, app.app_key, app.name, s.started_at, s.ended_at, s.activity_type
		FROM application_sessions s
		JOIN applications app ON app.id = s.application_id
		WHERE s.ended_at > ? AND s.started_at < ? AND s.activity_type IN (
			'foreground_interactive', 'foreground_passive', 'background_media', 'background_running'
		)
		ORDER BY s.started_at ASC, s.id ASC
	`, formatTime(spanStart), formatTime(spanEnd))
	if err != nil {
		return nil, fmt.Errorf("query application sessions: %w", err)
	}
	defer rows.Close()
	var out []spanRow
	for rows.Next() {
		var row spanRow
		if err := rows.Scan(&row.appID, &row.key, &row.name, &row.start, &row.end, &row.typ); err != nil {
			return nil, fmt.Errorf("scan application session: %w", err)
		}
		out = append(out, row)
	}
	return out, rows.Err()
}

// HourlyBreakdown returns 24 local-hour buckets for one day, each clipped to
// the hour boundaries so long sessions spread across hours instead of being
// attributed to the session start hour.
func (a *AppStore) HourlyBreakdown(day string) ([]HourUsage, error) {
	return a.hourlyBreakdown(day, a.loc())
}

func (a *AppStore) hourlyBreakdown(day string, loc *time.Location) ([]HourUsage, error) {
	loc = a.zone(loc)
	win, winEnd, err := dayWindow(day, loc)
	if err != nil {
		return nil, err
	}
	buckets := []dayBucket{{Date: day, Start: win, End: winEnd}}
	rows, err := a.sessionsInSpan(buckets)
	if err != nil {
		return nil, err
	}

	out := make([]HourUsage, 24)
	for h := range out {
		out[h].Hour = h
	}
	var msByHour [24][3]int64 // per-hour [interactive, passive, background] ms
	dayStart := buckets[0].Start
	dayEnd := buckets[0].End
	for _, row := range rows {
		start, err := parseTime(row.start)
		if err != nil {
			continue
		}
		end, err := parseTime(row.end)
		if err != nil || !end.After(start) {
			continue
		}
		kind := overlapKind(row.typ)
		if kind == "other" {
			continue
		}
		// Walk the overlap hour by hour. DST transitions can make an hour
		// shorter or longer than 60m; deriving each hour's real bounds from
		// the local wall clock keeps the buckets honest.
		cursor := start
		if cursor.Before(dayStart) {
			cursor = dayStart
		}
		if end.After(dayEnd) {
			end = dayEnd
		}
		seenHours := map[int]bool{}
		for cursor.Before(end) {
			// End of this hour is the next wall-clock hour; using the instant
			// keeps the slice honest across DST folds and skips.
			hourEnd := time.Date(cursor.Year(), cursor.Month(), cursor.Day(), cursor.Hour()+1, 0, 0, 0, loc)
			if !hourEnd.After(cursor) {
				hourEnd = cursor.Add(time.Hour)
			}
			chunkEnd := end
			if chunkEnd.After(hourEnd) {
				chunkEnd = hourEnd
			}
			if ms := chunkEnd.Sub(cursor).Milliseconds(); ms > 0 {
				hour := cursor.In(loc).Hour()
				if !seenHours[hour] {
					seenHours[hour] = true
					out[hour].Sessions++
				}
				switch kind {
				case "interactive":
					msByHour[hour][0] += ms
				case "passive":
					msByHour[hour][1] += ms
				case "background":
					msByHour[hour][2] += ms
				}
			}
			cursor = chunkEnd
		}
	}
	for hour := range out {
		inter := roundSeconds(msByHour[hour][0])
		passive := roundSeconds(msByHour[hour][1])
		out[hour].InteractiveSecs = inter
		out[hour].PassiveSecs = passive
		out[hour].ForegroundSecs = inter + passive
		out[hour].BackgroundSecs = roundSeconds(msByHour[hour][2])
	}
	return out, nil
}

// AppSessionRow is one row returned by AppSessions; it is the full raw range.
type AppSessionRow struct {
	ID      int64  `json:"id"`
	AppKey  string `json:"app_key"`
	Name    string `json:"name"`
	Start   string `json:"start"`
	End     string `json:"end"`
	Seconds int64  `json:"seconds"`
	Type    string `json:"type"`
}

// AppSessions lists recent application sessions for one app within [from,to],
// newest first, optionally clipped to the local day so detail views show the
// portion that belongs to the selected day.
func (a *AppStore) AppSessions(appKey string, r StatsRange, limit int) ([]AppSessionRow, error) {
	return a.appSessions(appKey, r, limit, a.loc())
}

func (a *AppStore) zone(loc *time.Location) *time.Location {
	if loc != nil {
		return loc
	}
	return a.loc()
}

// loc is the timezone day boundaries are evaluated in. Tests may pin it via
// AppStore.now; production uses the process local zone.
func (a *AppStore) loc() *time.Location {
	if a.now != nil {
		if t := a.now(); t.Location() != nil {
			return t.Location()
		}
	}
	return time.Local
}

func (a *AppStore) appSessions(appKey string, r StatsRange, limit int, loc *time.Location) ([]AppSessionRow, error) {
	if appKey == "" {
		return nil, fmt.Errorf("app_key is required")
	}
	if limit <= 0 {
		limit = 50
	}
	if limit > 500 {
		limit = 500
	}
	loc = a.zone(loc)
	buckets, err := rangeWindow(r, loc)
	if err != nil {
		return nil, err
	}
	spanStart := buckets[0].Start
	spanEnd := buckets[len(buckets)-1].End

	a.mu.Lock()
	defer a.mu.Unlock()
	a.store.mu.Lock()
	defer a.store.mu.Unlock()

	rows, err := a.store.db.Query(`
		SELECT s.id, app.app_key, app.name, s.started_at, s.ended_at, s.activity_type
		FROM application_sessions s
		JOIN applications app ON app.id = s.application_id
		WHERE app.app_key = ? AND s.ended_at > ? AND s.started_at < ? AND s.activity_type IN (
			'foreground_interactive', 'foreground_passive', 'background_media', 'background_running'
		)
		ORDER BY s.started_at DESC, s.id DESC
		LIMIT ?
	`, appKey, formatTime(spanStart), formatTime(spanEnd), limit)
	if err != nil {
		return nil, fmt.Errorf("query app sessions: %w", err)
	}
	defer rows.Close()

	out := []AppSessionRow{}
	for rows.Next() {
		var rawStart, rawEnd string
		var row AppSessionRow
		if err := rows.Scan(&row.ID, &row.AppKey, &row.Name, &rawStart, &rawEnd, &row.Type); err != nil {
			return nil, fmt.Errorf("scan app sessions: %w", err)
		}
		start, err := parseTime(rawStart)
		if err != nil {
			continue
		}
		end, err := parseTime(rawEnd)
		if err != nil || !end.After(start) {
			continue
		}
		secs := roundSeconds(overlapMillis(start, end, spanStart, spanEnd))
		if secs <= 0 {
			continue
		}
		row.Start = rawStart
		row.End = rawEnd
		row.Seconds = secs
		out = append(out, row)
	}
	return out, rows.Err()
}

// UsageSummary is the range-wide aggregate for the statistics header cards.
type UsageSummary struct {
	From               string `json:"from"`
	To                 string `json:"to"`
	ForegroundSeconds  int64  `json:"foreground_seconds"`
	InteractiveSeconds int64  `json:"interactive_seconds"`
	PassiveSeconds     int64  `json:"passive_seconds"`
	BackgroundSeconds  int64  `json:"background_seconds"`
	Sessions           int    `json:"sessions"`
	AppCount           int    `json:"app_count"`
	ActiveDays         int    `json:"active_days"`
}

// UsageSummary aggregates a range across apps in one call.
func (a *AppStore) UsageSummary(r StatsRange) (UsageSummary, error) {
	usage, err := a.UsageRange(r)
	if err != nil {
		return UsageSummary{}, err
	}
	daily, err := a.DailySeries(r)
	if err != nil {
		return UsageSummary{}, err
	}
	s := UsageSummary{From: r.From, To: r.To, AppCount: len(usage)}
	for _, u := range usage {
		s.ForegroundSeconds += u.ForegroundSecs
		s.InteractiveSeconds += u.InteractiveSecs
		s.PassiveSeconds += u.PassiveSecs
		s.BackgroundSeconds += u.BackgroundSecs
		s.Sessions += u.Sessions
	}
	for _, d := range daily {
		if d.ForegroundSecs > 0 {
			s.ActiveDays++
		}
	}
	return s, nil
}

// DaySwitches is one day's context-shift count.
type DaySwitches struct {
	Date  string `json:"date"`
	Count int    `json:"count"`
}

// SwitchStats reports context shifts: the number of times the foreground
// application changed between consecutive recorded session slices.
// (A same-app change between interactive and passive is not a switch.)
type SwitchStats struct {
	From  string        `json:"from"`
	To    string        `json:"to"`
	Total int           `json:"total"`
	ByDay []DaySwitches `json:"by_day"`
}

// SwitchCount returns the context-shift statistics over an inclusive range.
func (a *AppStore) SwitchCount(r StatsRange) (SwitchStats, error) {
	loc := a.loc()
	buckets, err := rangeWindow(r, loc)
	if err != nil {
		return SwitchStats{}, err
	}
	rows, err := a.sessionsInSpan(buckets)
	if err != nil {
		return SwitchStats{}, err
	}
	out := SwitchStats{From: r.From, To: r.To}
	index := make(map[string]int, len(buckets))
	for i, b := range buckets {
		out.ByDay = append(out.ByDay, DaySwitches{Date: b.Date})
		index[b.Date] = i
	}
	prev := ""
	for _, row := range rows {
		key := row.key
		if prev != "" && key != prev {
			start, perr := parseTime(row.start)
			if perr == nil {
				day := start.In(loc).Format(dateLayout)
				if i, ok := index[day]; ok {
					out.ByDay[i].Count++
				}
			}
			out.Total++
		}
		prev = key
	}
	return out, nil
}

// HourAppUsage is one hour's usage for one application (hourly matrix cell).
type HourAppUsage struct {
	Hour               int    `json:"hour"`
	AppKey             string `json:"app_key"`
	Name               string `json:"name"`
	ForegroundSeconds  int64  `json:"foreground_seconds"`
	InteractiveSeconds int64  `json:"interactive_seconds"`
	PassiveSeconds     int64  `json:"passive_seconds"`
}

// HourlyBreakdownByApp returns per-hour, per-app usage for one day (only
// nonzero cells), sorted by hour then foreground seconds descending.
func (a *AppStore) HourlyBreakdownByApp(day string) ([]HourAppUsage, error) {
	loc := a.loc()
	win, winEnd, err := dayWindow(day, loc)
	if err != nil {
		return nil, err
	}
	rows, err := a.sessionsInSpan([]dayBucket{{Date: day, Start: win, End: winEnd}})
	if err != nil {
		return nil, err
	}
	type cell struct {
		hour int
		app  string
	}
	msBy := map[cell]*[2]int64{}
	names := map[string]string{}
	for _, row := range rows {
		start, err := parseTime(row.start)
		if err != nil {
			continue
		}
		end, err := parseTime(row.end)
		if err != nil || !end.After(start) {
			continue
		}
		kind := overlapKind(row.typ)
		if kind == "other" {
			continue
		}
		names[row.key] = row.name
		cursor := start
		if cursor.Before(win) {
			cursor = win
		}
		if end.After(winEnd) {
			end = winEnd
		}
		for cursor.Before(end) {
			hourEnd := time.Date(cursor.Year(), cursor.Month(), cursor.Day(), cursor.Hour()+1, 0, 0, 0, loc)
			if !hourEnd.After(cursor) {
				hourEnd = cursor.Add(time.Hour)
			}
			chunkEnd := end
			if chunkEnd.After(hourEnd) {
				chunkEnd = hourEnd
			}
			if ms := chunkEnd.Sub(cursor).Milliseconds(); ms > 0 {
				c := cell{cursor.In(loc).Hour(), row.key}
				acc := msBy[c]
				if acc == nil {
					acc = &[2]int64{}
					msBy[c] = acc
				}
				if kind == "interactive" {
					acc[0] += ms
				} else if kind == "passive" {
					acc[1] += ms
				}
			}
			cursor = chunkEnd
		}
	}
	out := make([]HourAppUsage, 0, len(msBy))
	for c, acc := range msBy {
		inter := roundSeconds(acc[0])
		passive := roundSeconds(acc[1])
		if inter+passive == 0 {
			continue
		}
		out = append(out, HourAppUsage{Hour: c.hour, AppKey: c.app, Name: names[c.app],
			ForegroundSeconds: inter + passive, InteractiveSeconds: inter, PassiveSeconds: passive})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Hour != out[j].Hour {
			return out[i].Hour < out[j].Hour
		}
		if out[i].ForegroundSeconds != out[j].ForegroundSeconds {
			return out[i].ForegroundSeconds > out[j].ForegroundSeconds
		}
		return out[i].AppKey < out[j].AppKey
	})
	return out, nil
}
