//go:build windows

// Application usage persistence: app registry, session rows, daily summaries,
// and timeline queries. Batched writes keep SQLite traffic low: the tracker
// delivers sessions here and they are flushed every flushInterval.
package stats

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"
)

// FlushInterval is how often pending application sessions are written.
// Exported so the app loop can flush on the same cadence.
const FlushInterval = 20 * time.Second

// AppRecord is one registered application.
type AppRecord struct {
	ID      int64
	AppKey  string
	Name    string
	ExePath string
}

// AppUsage is the legacy alias for AppUsageRow (per-application usage over a
// date range; a single day is the degenerate range From == To).
type AppUsage = AppUsageRow

// AppStore persists application sessions. All writes go through the same
// mutex as the main Store because they share one SQLite connection.
type AppStore struct {
	mu         sync.Mutex
	store      *Store
	appIDs     map[string]int64
	pending    []pendingSession
	flushTimer *time.Timer
	now        func() time.Time
}

type pendingSession struct {
	appKey string
	name   string
	exe    string
	pid    uint32
	start  time.Time
	end    time.Time
	ms     int64
	typ    string
	// day is the local wall-clock date the caller attributed this slice to.
	// It is fixed at Record time (before midnight for the pre-midnight slice,
	// the next day for the post-midnight slice) and wins over deriving the day
	// from start during Flush.
	day string
}

func NewAppStore(store *Store) *AppStore {
	a := &AppStore{store: store, appIDs: make(map[string]int64), now: time.Now}
	return a
}

// Record queues a session for the next flush. Non-blocking; queue growth is
// bounded by flushInterval and realistic switch rates.
func (a *AppStore) Record(appKey, name, exe string, pid uint32, start, end time.Time, sessionType string, day ...string) {
	if appKey == "" || !end.After(start) {
		return
	}
	localDay := ""
	if len(day) > 0 {
		localDay = day[0]
	}
	if localDay == "" {
		// A single Record call may span midnight when a caller does not split
		// it first; store it under the last local day it overlaps so an
		// incremental rebuild of that day picks it up.
		localDay = sessionDateForRange(start, end, a.loc())
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.pending = append(a.pending, pendingSession{
		appKey: appKey, name: name, exe: exe, pid: pid,
		start: start, end: end,
		ms:  end.Sub(start).Milliseconds(),
		typ: sessionType,
		day: localDay,
	})
}

// PendingCount returns how many sessions await flush (test use).
func (a *AppStore) PendingCount() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return len(a.pending)
}

// Flush writes all pending sessions inside one transaction.
func (a *AppStore) Flush() error {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.flushLocked()
}

func (a *AppStore) flushLocked() error {
	if len(a.pending) == 0 {
		return nil
	}
	batch := a.pending
	a.pending = nil

	store := a.store
	store.mu.Lock()
	defer store.mu.Unlock()

	// Re-queueing a batch that did not commit is essential: every early return
	// before Commit (begin, insert, daily summary) must keep those sessions for
	// the next flush, or they are silently lost.
	requeue := func() { a.pending = append(batch, a.pending...) }

	tx, err := store.db.Begin()
	if err != nil {
		requeue()
		return fmt.Errorf("begin app flush: %w", err)
	}
	defer rollback(tx)

	loc := a.loc()
	touched := map[string]bool{}
	for _, p := range batch {
		appID, err := a.ensureAppTx(tx, p.appKey, p.name, p.exe)
		if err != nil {
			requeue()
			return err
		}

		day := sessionLocalDate(p, loc)
		_, err = tx.Exec(`
			INSERT INTO application_sessions
				(application_id, pid, started_at, ended_at, duration_ms, activity_type, source, local_date)
			VALUES (?, ?, ?, ?, ?, ?, 'win_event', ?)
		`, appID, p.pid, formatTime(p.start), formatTime(p.end), p.ms, p.typ, day)
		if err != nil {
			requeue()
			return fmt.Errorf("insert application session: %w", err)
		}
		seq := SplitSessionAcrossDays(startEnd{start: p.start, end: p.end}, loc)
		for _, span := range seq {
			touched[span.date] = true
		}
	}

	// Rebuild the daily roll-up for every day the batch touched from the
	// detail rows, so a session that crosses midnight is attributed by its
	// real overlap on each day instead of by its start date alone.
	if len(touched) > 0 {
		days := make([]string, 0, len(touched))
		for d := range touched {
			days = append(days, d)
		}
		sort.Strings(days)
		buckets := make([]dayBucket, 0, len(days))
		for _, d := range days {
			start, end, err := dayWindow(d, loc)
			if err != nil {
				requeue()
				return err
			}
			buckets = append(buckets, dayBucket{Date: d, Start: start, End: end})
		}
		if err := rebuildSummariesTx(tx, buckets); err != nil {
			requeue()
			return err
		}
	}

	if err := tx.Commit(); err != nil {
		requeue()
		return fmt.Errorf("commit app flush: %w", err)
	}
	return nil
}

// ensureAppTx returns the id of the application row, creating it if new.
func (a *AppStore) ensureAppTx(tx *sql.Tx, appKey, name, exe string) (int64, error) {
	if id, ok := a.appIDs[appKey]; ok {
		// Update the display name if we learned a better one.
		if name != "" {
			_, _ = tx.Exec(`UPDATE applications SET name = ?, updated_at = CURRENT_TIMESTAMP WHERE id = ? AND name = ''`, name, id)
		}
		return id, nil
	}

	var id int64
	var existingName string
	err := tx.QueryRow(`SELECT id, name FROM applications WHERE app_key = ?`, appKey).Scan(&id, &existingName)
	if err == nil {
		a.appIDs[appKey] = id
		if name != "" && existingName == "" {
			_, _ = tx.Exec(`UPDATE applications SET name = ?, updated_at = CURRENT_TIMESTAMP WHERE id = ?`, name, id)
		}
		return id, nil
	}
	if err != sql.ErrNoRows {
		return 0, fmt.Errorf("lookup application: %w", err)
	}

	displayName := name
	if displayName == "" {
		displayName = appKey
	}
	res, err := tx.Exec(`
		INSERT INTO applications (app_key, name, executable_path)
		VALUES (?, ?, ?)
		ON CONFLICT(app_key) DO UPDATE SET updated_at = CURRENT_TIMESTAMP
	`, appKey, displayName, exe)
	if err != nil {
		return 0, fmt.Errorf("insert application: %w", err)
	}
	id, err = res.LastInsertId()
	if err != nil {
		return 0, fmt.Errorf("application id: %w", err)
	}
	a.appIDs[appKey] = id
	return id, nil
}

// TimelineEntry is one line of the application activity timeline.
type TimelineEntry struct {
	Start  string `json:"start"`
	End    string `json:"end"`
	AppKey string `json:"app_key"`
	Name   string `json:"name"`
	Type   string `json:"type"`
}

// Timeline returns the day's application sessions merged for display, as
// local-time HH:MM strings. The query window is the real local-day span and
// overlaps midnight, so a session coming in from the previous day shows the
// part that falls on this day (clipped at 00:00..24:00 bounds).
func (a *AppStore) Timeline(day string, maxGap time.Duration) ([]TimelineEntry, error) {
	loc := a.loc()
	start, end, err := dayWindow(day, loc)
	if err != nil {
		return nil, err
	}

	a.mu.Lock()
	defer a.mu.Unlock()
	a.store.mu.Lock()
	defer a.store.mu.Unlock()

	rows, err := a.store.db.Query(`
		SELECT s.started_at, s.ended_at, app.app_key, app.name, s.activity_type
		FROM application_sessions s
		JOIN applications app ON app.id = s.application_id
		WHERE s.ended_at > ? AND s.started_at < ?
		ORDER BY s.started_at ASC, s.id ASC
	`, formatTime(start), formatTime(end))
	if err != nil {
		return nil, fmt.Errorf("query timeline: %w", err)
	}
	defer rows.Close()

	var entries []TimelineEntry
	for rows.Next() {
		var rawStart, rawEnd string
		var e TimelineEntry
		if err := rows.Scan(&rawStart, &rawEnd, &e.AppKey, &e.Name, &e.Type); err != nil {
			return nil, fmt.Errorf("scan timeline: %w", err)
		}
		startAt, err := parseTime(rawStart)
		if err != nil {
			continue
		}
		endAt, err := parseTime(rawEnd)
		if err != nil || !endAt.After(startAt) {
			continue
		}
		// Clip to the queried local day so a cross-midnight row renders as the
		// portion visible on this day rather than bleeding outside the canvas.
		if startAt.Before(start) {
			startAt = start
		}
		if endAt.After(end) {
			endAt = end
		}
		if !endAt.After(startAt) {
			continue
		}
		e.Start = startAt.In(loc).Format("15:04")
		e.End = endAt.In(loc).Format("15:04")
		if endAt.Equal(end) {
			// A slice ending exactly at midnight would format as 00:00, which
			// the frontend reads as "00:00" once and as 24:00 when start > 0.
			// Keep the semantic end-of-day marker.
			e.End = "24:00"
		}
		entries = append(entries, e)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	// Merge adjacent same-app same-type entries within maxGap, using parsed
	// minutes rather than lexicographic HH:MM comparison.
	merged := make([]TimelineEntry, 0, len(entries))
	for _, e := range entries {
		if len(merged) > 0 {
			last := &merged[len(merged)-1]
			if last.AppKey == e.AppKey && last.Type == e.Type && e.Start <= addMinutes(last.End, int(maxGap.Minutes())) {
				last.End = e.End
				continue
			}
		}
		merged = append(merged, e)
	}
	return merged, nil
}

func addMinutes(hhmm string, minutes int) string {
	const layout = "15:04"
	t, err := time.Parse(layout, hhmm)
	if err != nil {
		return hhmm
	}
	return t.Add(time.Duration(minutes) * time.Minute).Format(layout)
}

// Prune deletes application data older than the retention window.
func (a *AppStore) Prune(retentionDays int) error {
	if retentionDays <= 0 {
		return nil
	}
	loc := a.loc()
	cutoff := a.now().In(loc).AddDate(0, 0, -retentionDays).Format("2006-01-02")
	cutoffTime, _, err := dayWindow(cutoff, loc)
	if err != nil {
		return err
	}

	a.mu.Lock()
	defer a.mu.Unlock()
	a.store.mu.Lock()
	defer a.store.mu.Unlock()

	tx, err := a.store.db.Begin()
	if err != nil {
		return fmt.Errorf("begin prune: %w", err)
	}
	defer rollback(tx)
	// Preserve any part of a cross-midnight session that falls on or after
	// the cutoff: trim its start to the cutoff instant instead of deleting
	// the whole row because it began one day earlier.
	trimRows, err := tx.Query(`
		SELECT id, ended_at FROM application_sessions
		WHERE started_at < ? AND ended_at > ?
	`, formatTime(cutoffTime), formatTime(cutoffTime))
	if err != nil {
		return fmt.Errorf("query cross-cutoff sessions: %w", err)
	}
	type trimRow struct {
		id  int64
		end time.Time
	}
	var trims []trimRow
	for trimRows.Next() {
		var id int64
		var rawEnd string
		if err := trimRows.Scan(&id, &rawEnd); err != nil {
			trimRows.Close()
			return fmt.Errorf("scan cross-cutoff session: %w", err)
		}
		if endAt, err := parseTime(rawEnd); err == nil {
			trims = append(trims, trimRow{id: id, end: endAt})
		}
	}
	if err := trimRows.Err(); err != nil {
		trimRows.Close()
		return err
	}
	trimRows.Close()
	for _, tr := range trims {
		if _, err := tx.Exec(`
			UPDATE application_sessions SET started_at = ?, duration_ms = ?, local_date = ? WHERE id = ?
		`, formatTime(cutoffTime), tr.end.Sub(cutoffTime).Milliseconds(), cutoff, tr.id); err != nil {
			return fmt.Errorf("trim cross-cutoff session: %w", err)
		}
	}
	if _, err := tx.Exec(`
		DELETE FROM application_sessions WHERE ended_at <= ?
	`, formatTime(cutoffTime)); err != nil {
		return fmt.Errorf("prune sessions: %w", err)
	}
	if _, err := tx.Exec(`
		DELETE FROM application_daily_summary WHERE date < ?
	`, cutoff); err != nil {
		return fmt.Errorf("prune summaries: %w", err)
	}
	// A trimmed session may still contribute to the cutoff day's summary;
	// rebuild that day from the remaining detail rows.
	buckets, err := rangeWindow(StatsRange{From: cutoff, To: cutoff}, loc)
	if err != nil {
		return err
	}
	if err := rebuildSummariesTx(tx, buckets); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit prune: %w", err)
	}
	return nil
}

// OrphanedSession is a session left open by an abnormal exit, recovered
// from the app_meta heartbeat at startup.
type OrphanedSession struct {
	AppKey     string
	Name       string
	Exe        string
	PID        uint32
	Start      time.Time
	Heartbeat  time.Time // last witnessed activity; the session closes here
	SessionTyp string
}

// SaveOpenSession persists the currently-open session as a crash-recovery
// record. Called periodically from the tracker loop; an abnormal exit then
// loses at most the heartbeat interval.
func (a *AppStore) SaveOpenSession(s *OrphanedSession) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.store.mu.Lock()
	defer a.store.mu.Unlock()

	if s == nil {
		_, err := a.store.db.Exec(`DELETE FROM app_meta WHERE key = 'open_session'`)
		return err
	}

	payload, err := json.Marshal(map[string]any{
		"app_key":     s.AppKey,
		"name":        s.Name,
		"exe":         s.Exe,
		"pid":         s.PID,
		"start":       formatTime(s.Start),
		"heartbeat":   formatTime(s.Heartbeat),
		"session_typ": s.SessionTyp,
	})
	if err != nil {
		return fmt.Errorf("marshal open session: %w", err)
	}

	_, err = a.store.db.Exec(`
		INSERT INTO app_meta (key, value) VALUES ('open_session', ?)
		ON CONFLICT(key) DO UPDATE SET value = excluded.value
	`, string(payload))
	if err != nil {
		return fmt.Errorf("save open session: %w", err)
	}
	return nil
}

// RecoverOpenSession reads and clears the crash-recovery record. The caller
// decides what to do with it; clearing happens first so a crash during
// recovery cannot double-count.
func (a *AppStore) RecoverOpenSession() (*OrphanedSession, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.store.mu.Lock()
	defer a.store.mu.Unlock()

	var payload string
	err := a.store.db.QueryRow(`SELECT value FROM app_meta WHERE key = 'open_session'`).Scan(&payload)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read open session: %w", err)
	}

	// Clear first: a crash mid-recovery then loses the record rather than
	// re-billing the same time on the next start.
	if _, err := a.store.db.Exec(`DELETE FROM app_meta WHERE key = 'open_session'`); err != nil {
		return nil, fmt.Errorf("clear open session: %w", err)
	}

	var data struct {
		AppKey     string `json:"app_key"`
		Name       string `json:"name"`
		Exe        string `json:"exe"`
		PID        uint32 `json:"pid"`
		Start      string `json:"start"`
		Heartbeat  string `json:"heartbeat"`
		SessionTyp string `json:"session_typ"`
	}
	if err := json.Unmarshal([]byte(payload), &data); err != nil {
		return nil, fmt.Errorf("parse open session: %w", err)
	}

	start, err := parseTime(data.Start)
	if err != nil {
		return nil, fmt.Errorf("parse open session start: %w", err)
	}
	heartbeat, err := parseTime(data.Heartbeat)
	if err != nil {
		return nil, fmt.Errorf("parse open session heartbeat: %w", err)
	}

	return &OrphanedSession{
		AppKey:     data.AppKey,
		Name:       data.Name,
		Exe:        data.Exe,
		PID:        data.PID,
		Start:      start,
		Heartbeat:  heartbeat,
		SessionTyp: data.SessionTyp,
	}, nil
}

// NormalizeExcludedApps splits the comma-separated exclusion setting.
func NormalizeExcludedApps(s string) []string {
	var out []string
	for _, part := range strings.Split(s, ",") {
		part = strings.ToLower(strings.TrimSpace(part))
		if part != "" {
			out = append(out, part)
		}
	}
	return out
}
