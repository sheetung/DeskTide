package app

import (
	"log"
	"strings"
	"sync"
	"time"

	"desktide/internal/activity"
	"desktide/internal/config"
	"desktide/internal/notify"
	"desktide/internal/reminder"
	"desktide/internal/stats"
	"desktide/internal/tracker"
	"desktide/internal/version"
)

const (
	statusManualPaused = "manual_paused"
	statusBreakMode    = "break_mode"
	breakDuration      = 10 * time.Minute
	snoozeDuration     = 5 * time.Minute
	autoPauseThreshold = 60 * time.Second
)

type Snapshot struct {
	Version                     string `json:"version"`
	HasUpdate                   bool   `json:"has_update"`
	LatestVersion               string `json:"latest_version"`
	ReleaseURL                  string `json:"release_url"`
	Status                      string `json:"status"`
	IdleSeconds                 int64  `json:"idle_seconds"`
	IdleAccumulatedSeconds      int64  `json:"idle_accumulated_seconds"`
	AccumulatedSeconds          int64  `json:"accumulated_seconds"`
	RemainingSeconds            int64  `json:"remaining_seconds"`
	RemindAfterMinutes          int    `json:"remind_after_minutes"`
	IdleResetMinutes            int    `json:"idle_reset_minutes"`
	CheckIntervalSeconds        int    `json:"check_interval_seconds"`
	DetectionMode               string `json:"detection_mode"`
	IdleThresholdSeconds        int    `json:"idle_threshold_seconds"`
	MediaCompensation           bool   `json:"media_compensation"`
	MediaCompensationCapMinutes int    `json:"media_compensation_cap_minutes"`
	AppTrackingEnabled          bool   `json:"app_tracking_enabled"`
	AudioDetectionEnabled       bool   `json:"audio_detection_enabled"`
	ExcludedApps                string `json:"excluded_apps"`
	DataRetentionDays           int    `json:"data_retention_days"`
	RecordWindowTitles          bool   `json:"record_window_titles"`
	NotificationTitle           string `json:"notification_title"`
	NotificationMessage         string `json:"notification_message"`
	Theme                       string `json:"theme"`
	NotificationError           string `json:"notification_error"`
	Locale                      string `json:"locale"`
	Paused                      bool   `json:"paused"`
	OnBreak                     bool   `json:"on_break"`
	BreakEndsAt                 string `json:"break_ends_at"`
	UpdatedAt                   string `json:"updated_at"`
}

// ActivityDetector is the input-idle source. *activity.Detector satisfies it;
// tests substitute a scripted detector.
type ActivityDetector interface {
	IdleDuration() (time.Duration, error)
}

// App owns the composition root (store, notifier, pump, collector, reminder
// loops). The heavy lifting lives in stats_collector.go and reminder_loop.go;
// App exposes the methods the tray and RPC surface call.
type App struct {
	mu       sync.RWMutex
	cfg      config.Config
	detector ActivityDetector
	notifier *notify.WindowsNotifier
	store    *stats.Store
	appStore *stats.AppStore
	engine   *reminder.Engine
	fusion   *activity.Fusion
	tracker  *tracker.Tracker
	pump     *activity.Pump
	events   <-chan activity.Event

	// collector turns activity samples into persisted application sessions. It
	// runs on its own cadence and does not depend on the reminder loop's pause
	// or break state. Nil when tracking is unavailable.
	collector *statsCollector

	// now, after and newTimer are seams so loops are deterministic in tests.
	now      func() time.Time
	after    func(time.Duration) <-chan time.Time
	newTimer func(time.Duration) *time.Timer

	// quit is closed by Quit to ask the reminder loop to return; tests use it
	// to end Run without leaving goroutines behind.
	quitOnce sync.Once
	quit     chan struct{}

	locale     string
	state      Snapshot
	paused     bool
	breakUntil time.Time
	updateInfo version.UpdateInfo // Latest version information

	// Multi-source activity state, updated by the pump and the poll loop.
	snapshotMu  sync.Mutex
	fg          activity.ForegroundInfo
	fgAt        time.Time
	screenOn    bool
	screenKnown bool
	sysSleep    bool
	sysLocked   bool
}

func New(dbPath string, currentVersion string) (*App, error) {
	store, cfg, err := stats.Open(dbPath)
	if err != nil {
		return nil, err
	}

	locale, err := store.LoadLocale()
	if err != nil {
		return nil, err
	}

	n := notify.NewWindowsNotifier()
	n.SetLocale(locale)

	// Apply localized default notification text for zh-CN
	if locale == "zh-CN" {
		def := config.Default()
		if cfg.NotificationTitle == def.NotificationTitle && cfg.NotificationMessage == def.NotificationMessage {
			cfg.NotificationTitle = "久坐提醒"
			cfg.NotificationMessage = "你已经坐了一段时间了，起来活动一下吧。"
			if err := store.SaveConfig(cfg); err != nil {
				return nil, err
			}
		}
	}

	app := &App{
		cfg:      cfg,
		detector: activity.NewDetector(),
		notifier: &n,
		store:    store,
		locale:   locale,
		now:      time.Now,
		after:    time.After,
		newTimer: time.NewTimer,
		quit:     make(chan struct{}),
	}
	app.rebuildLocked(cfg)
	app.resetStateLocked(string(reminder.StateIdle))
	app.initActivityTracking()

	// Initialize version info (async check for updates)
	go func() {
		updateInfo := version.CheckUpdate(currentVersion)
		app.mu.Lock()
		app.updateInfo = updateInfo
		app.state.Version = currentVersion
		app.state.HasUpdate = updateInfo.HasUpdate
		app.state.LatestVersion = updateInfo.LatestVersion
		app.state.ReleaseURL = updateInfo.ReleaseURL
		app.mu.Unlock()
	}()

	return app, nil
}

// initActivityTracking starts the Windows event pump and the application
// tracker. Failures degrade to the classic input-only behavior.
func (a *App) initActivityTracking() {
	a.appStore = stats.NewAppStore(a.store)
	a.tracker = tracker.NewTracker(func(sessions []tracker.Session) {
		for _, s := range sessions {
			for _, part := range tracker.SplitAcrossDays(s) {
				// The slice's own start date is the wall-clock day it belongs
				// to (SplitAcrossDays cuts at local midnight); pass it so Flush
				// does not re-derive a day from clock changes.
				day := part.Start.In(part.Start.Location()).Format("2006-01-02")
				a.appStore.Record(s.AppKey, s.Name, s.ExePath, s.PID, part.Start, part.End, string(part.Type), day)
			}
		}
	})
	a.tracker.SetExcludedApps(stats.NormalizeExcludedApps(a.cfg.ExcludedApps))

	fusionCfg := activity.FusionConfig{
		IdleThreshold:        time.Duration(a.cfg.IdleThresholdSeconds) * time.Second,
		MediaCompensation:    a.cfg.MediaCompensation,
		MediaCompensationCap: time.Duration(a.cfg.MediaCompensationCapMinutes) * time.Minute,
	}
	a.fusion = activity.NewFusion(fusionCfg)

	// Close any session left open by an abnormal exit before the pump and
	// the poll loop can open new ones.
	a.recoverOrphanedSession()

	a.collector = newStatsCollector(a)

	pump, err := activity.StartPump(64)
	if err != nil {
		log.Printf("activity pump unavailable, falling back to polling only: %v", err)
		a.pump = nil
		a.events = nil
		return
	}
	a.pump = pump
	a.events = pump.Events()
}

// consumeEvents reads the Windows pump channel and hands each event to
// the activity state machine. Runs on its own goroutine for the process life.
func (a *App) consumeEvents() {
	if a.events == nil {
		return
	}
	for ev := range a.events {
		a.applyEvent(ev)
	}
}

// applyEvent updates the pump-fed snapshot state for one Windows event.
// Events may arrive from the pump goroutine while the collector samples on
// its own loop, so both sides synchronize through the App's locks:
//
//	order  1. snapshotMu    (fg/screen/session flags)
//	       2. mu           (config, paused, break)
//	then   tracker methods take the tracker mutex.
//
// No path takes these in the opposite order, which keeps the split loops
// deadlock-free. The caller must not hold either App lock.
func (a *App) applyEvent(ev activity.Event) {
	a.snapshotMu.Lock()
	a.mu.RLock()
	tracking := a.cfg.AppTrackingEnabled
	a.mu.RUnlock()

	switch ev.Kind {
	case activity.KindForeground:
		a.fg = ev.Foreground
		a.fgAt = time.Unix(0, ev.At)
		if a.tracker != nil && tracking {
			a.tracker.OnForeground(ev.Foreground, a.fgAt, a.lastInputTime())
		}
	case activity.KindSuspend:
		a.sysSleep = true
		if a.tracker != nil {
			a.tracker.OnSystemEvent(time.Unix(0, ev.At))
		}
	case activity.KindResume:
		a.sysSleep = false
		// Re-detect the foreground after waking; no event fires on its own.
		if info, ok := activity.ReadForeground(); ok {
			a.fg = info
			a.fgAt = time.Unix(0, ev.At)
		}
	case activity.KindLock:
		// A lock makes the session unavailable until an unlock event arrives.
		a.sysLocked = true
		if a.tracker != nil {
			a.tracker.OnSystemEvent(time.Unix(0, ev.At))
		}
	case activity.KindLogoff:
		// Logoff ends the session, so close app sessions like a lock does.
		// It also clears any preserved locked flag: the next logon starts a
		// fresh session and must not inherit the previous one's lock state.
		a.sysLocked = false
		if a.tracker != nil {
			a.tracker.OnSystemEvent(time.Unix(0, ev.At))
		}
	case activity.KindUnlock:
		a.sysLocked = false
	case activity.KindMonitor:
		a.screenKnown = true
		a.screenOn = ev.PowerSetting == activity.MonitorOn
	case activity.KindEndSession:
		if a.tracker != nil {
			a.tracker.OnSystemEvent(time.Unix(0, ev.At))
		}
		a.snapshotMu.Unlock()
		a.flushAppStore()
		return
	}
	a.snapshotMu.Unlock()
}

// lastInputTime reconstructs the wall-clock time of the last input from the
// current idle duration. Best effort: failures read as "now".
func (a *App) lastInputTime() time.Time {
	now := time.Now
	if a.now != nil {
		now = a.now
	}
	idle, err := a.detector.IdleDuration()
	if err != nil {
		return now()
	}
	return now().Add(-idle)
}

// flushAppStore writes pending application sessions to SQLite.
func (a *App) flushAppStore() {
	if a.appStore == nil {
		return
	}
	if err := a.appStore.Flush(); err != nil {
		log.Printf("app store flush: %v", err)
	}
}

// recoverOrphanedSession closes a session left open by an abnormal exit at
// its last heartbeat, so suspend/crash time is never billed. Called once
// at startup, before any new session can open.
func (a *App) recoverOrphanedSession() {
	if a.appStore == nil {
		return
	}
	orphan, err := a.appStore.RecoverOpenSession()
	if err != nil {
		log.Printf("open session recovery: %v", err)
		return
	}
	if orphan == nil {
		return
	}

	// Sanity: a corrupt or absurd heartbeat closes at the start instead.
	end := orphan.Heartbeat
	if !end.After(orphan.Start) || end.Sub(orphan.Start) > 24*time.Hour {
		end = orphan.Start
	}

	typ := orphan.SessionTyp
	if typ == "" {
		typ = string(tracker.TypeForegroundInteractive)
	}

	log.Printf("recovering orphaned session: app=%s start=%s heartbeat=%s",
		orphan.AppKey, orphan.Start.Format("15:04:05"), end.Format("15:04:05"))
	// A recovered session may span midnight; cut it at local midnights so each
	// slice is attributed to the day it belongs to.
	for cursor := orphan.Start; cursor.Before(end); {
		day := cursor.In(cursor.Location()).Format("2006-01-02")
		y, m, d := cursor.Date()
		next := time.Date(y, m, d+1, 0, 0, 0, 0, cursor.Location())
		sliceEnd := end
		if sliceEnd.After(next) {
			sliceEnd = next
		}
		a.appStore.Record(orphan.AppKey, orphan.Name, orphan.Exe, orphan.PID,
			cursor, sliceEnd, typ, day)
		cursor = sliceEnd
	}
	if err := a.appStore.Flush(); err != nil {
		log.Printf("open session recovery flush: %v", err)
	}
}

// fusionIdle is the input-silence threshold at which audio evidence starts
// being consulted.
func fusionIdle(cfg config.Config) time.Duration {
	if cfg.IdleThresholdSeconds > 0 {
		return time.Duration(cfg.IdleThresholdSeconds) * time.Second
	}
	return time.Duration(config.Default().IdleThresholdSeconds) * time.Second
}

// mergeConfigDefaults fills unset (zero) fields of incoming with the
// current values. The classic settings always arrive explicitly; the
// activity-tracking settings are new and older clients omit them.
func mergeConfigDefaults(current, incoming config.Config) config.Config {
	if incoming.Theme == "" {
		incoming.Theme = current.Theme
	}
	if incoming.DetectionMode == "" {
		incoming.DetectionMode = current.DetectionMode
	}
	if incoming.IdleThresholdSeconds == 0 {
		incoming.IdleThresholdSeconds = current.IdleThresholdSeconds
	}
	if incoming.MediaCompensationCapMinutes == 0 {
		incoming.MediaCompensationCapMinutes = current.MediaCompensationCapMinutes
	}
	if incoming.DataRetentionDays == 0 {
		incoming.DataRetentionDays = current.DataRetentionDays
	}
	if incoming.ExcludedApps == "" {
		incoming.ExcludedApps = current.ExcludedApps
	}
	return incoming
}

// baseName lower-cases an executable path's base name into an app key.
func baseName(path string) string {
	for i := len(path) - 1; i >= 0; i-- {
		if path[i] == '\\' || path[i] == '/' {
			return strings.ToLower(path[i+1:])
		}
	}
	return strings.ToLower(path)
}

func (a *App) SetControlCenterURL(url string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.notifier.SetOpenURL(url)
}

func (a *App) Stats(rangeKey string) (stats.Summary, error) {
	return a.store.Summary(rangeKey, time.Now())
}

// AppUsage returns per-application usage for today, sorted by foreground
// time. Empty when tracking has never been enabled.
func (a *App) AppUsage() ([]stats.AppUsage, error) {
	if a.appStore == nil {
		return nil, nil
	}
	return a.appStore.Usage(time.Now().Format("2006-01-02"))
}

// AppTimeline returns today's merged application activity timeline.
func (a *App) AppTimeline() ([]stats.TimelineEntry, error) {
	if a.appStore == nil {
		return nil, nil
	}
	return a.appStore.Timeline(time.Now().Format("2006-01-02"), tracker.NoiseFloor)
}

// AppTimelineFor returns the merged application activity timeline for one day.
func (a *App) AppTimelineFor(day string) ([]stats.TimelineEntry, error) {
	if a.appStore == nil {
		return nil, nil
	}
	return a.appStore.Timeline(day, tracker.NoiseFloor)
}

// AppUsageRange returns per-application usage for an inclusive local-date
// range, clipped to each local day. Empty when tracking has never been enabled.
func (a *App) AppUsageRange(r stats.StatsRange) ([]stats.AppUsageRow, error) {
	if a.appStore == nil {
		return []stats.AppUsageRow{}, nil
	}
	return a.appStore.UsageRange(r)
}

// AppUsageSummary aggregates a range across apps for the statistics header.
func (a *App) AppUsageSummary(r stats.StatsRange) (stats.UsageSummary, error) {
	if a.appStore == nil {
		return stats.UsageSummary{From: r.From, To: r.To}, nil
	}
	return a.appStore.UsageSummary(r)
}

// AppSwitchStats returns context-shift counts (foreground app changes).
func (a *App) AppSwitchStats(r stats.StatsRange) (stats.SwitchStats, error) {
	if a.appStore == nil {
		return stats.SwitchStats{From: r.From, To: r.To, ByDay: []stats.DaySwitches{}}, nil
	}
	return a.appStore.SwitchCount(r)
}

// AppHourlyByApp returns per-hour per-app usage for one day.
func (a *App) AppHourlyByApp(day string) ([]stats.HourAppUsage, error) {
	if a.appStore == nil {
		return []stats.HourAppUsage{}, nil
	}
	return a.appStore.HourlyBreakdownByApp(day)
}

// AppDailySeries returns per-day totals for an inclusive date range.
func (a *App) AppDailySeries(r stats.StatsRange) ([]stats.DayUsage, error) {
	if a.appStore == nil {
		return []stats.DayUsage{}, nil
	}
	return a.appStore.DailySeries(r)
}

// AppHourlyBreakdown returns the 24 local-hour buckets for one day.
func (a *App) AppHourlyBreakdown(day string) ([]stats.HourUsage, error) {
	if a.appStore == nil {
		return nil, nil
	}
	return a.appStore.HourlyBreakdown(day)
}

// AppSessions lists recent sessions for one app inside an inclusive range.
func (a *App) AppSessions(appKey string, r stats.StatsRange, limit int) ([]stats.AppSessionRow, error) {
	if a.appStore == nil {
		return []stats.AppSessionRow{}, nil
	}
	return a.appStore.AppSessions(appKey, r, limit)
}

// ParseStatsRange resolves API date parameters against the app store's zone.
func (a *App) ParseStatsRange(from, to string) (stats.StatsRange, error) {
	if a.appStore == nil {
		return stats.ParseStatsRange(from, to, time.Local, time.Now())
	}
	return a.appStore.ParseStatsRangeFor(from, to)
}

// Shutdown stops the background loops, drains pending sessions and closes
// the database. Safe to call once from the tray loop's exit path; tests call
// it via t.Cleanup after stopping their own loops.
func (a *App) Shutdown() {
	log.Println("app shutting down...")
	a.Quit()
	a.mu.Lock()
	appStore, tr, pump, store := a.appStore, a.tracker, a.pump, a.store
	collector := a.collector
	a.mu.Unlock()

	if pump != nil {
		// Stop the event source first so no old event can wake the tracker
		// while final sessions are being closed.
		pump.Stop()
	}
	if collector != nil {
		collector.Stop()
	}
	if tr != nil {
		tr.Flush(a.now())
	}
	if appStore != nil {
		if err := appStore.Flush(); err != nil {
			log.Printf("app store final flush: %v", err)
		}
		// Clean exit: no session left open, so clear the crash record.
		_ = appStore.SaveOpenSession(nil)
		if collector == nil && appStore.PendingCount() > 0 {
			log.Printf("app store: %d sessions were not persisted", appStore.PendingCount())
		}
		_ = store.Close()
	} else if store != nil {
		_ = store.Close()
	}
	log.Println("app shutdown complete")
}

// Run starts the independent reminder and statistics loops. They share the
// activity state through App's locks but run on separate cadences: pausing or
// taking a break stops only the reminder side, so application usage keeps
// being recorded and flushed. Returns when the reminder loop stops (tray quit).
func (a *App) Run() {
	if a.after == nil {
		a.after = time.After
	}
	if a.now == nil {
		a.now = time.Now
	}
	statsDone := make(chan struct{})
	go func() {
		defer close(statsDone)
		a.runStatsLoop()
	}()
	a.runReminderLoop()
	// Reminder loop ended (Quit or custom seam); ask the collector to stop too
	// so Run returns cleanly; Shutdown remains idempotent.
	if a.collector != nil {
		a.collector.Stop()
	}
	<-statsDone
}

// Quit asks Run's reminder loop to return at the next interval. Shutdown calls
// it before waiting; tests call it directly.
func (a *App) Quit() {
	a.quitOnce.Do(func() {
		if a.quit != nil {
			close(a.quit)
		}
	})
}

func (a *App) Locale() string {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.locale
}

func (a *App) Snapshot() Snapshot {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.state
}

func (a *App) SetLocale(locale string) error {
	if err := a.store.SaveLocale(locale); err != nil {
		return err
	}

	a.mu.Lock()
	defer a.mu.Unlock()

	prevLocale := a.locale
	if locale == "en" || locale == "en-US" {
		a.locale = "en-US"
	} else {
		a.locale = "zh-CN"
	}

	// Update notification defaults when locale changes and text hasn't been customized
	if prevLocale != a.locale {
		enDef := "You've been active for a while. Time to stand up and stretch."
		zhDef := "你已经坐了一段时间了，起来活动一下吧。"
		enTitle := "DeskTide"
		zhTitle := "久坐提醒"

		if a.locale == "zh-CN" && a.state.NotificationTitle == enTitle && a.state.NotificationMessage == enDef {
			a.cfg.NotificationTitle = zhTitle
			a.cfg.NotificationMessage = zhDef
		} else if a.locale == "en-US" && a.state.NotificationTitle == zhTitle && a.state.NotificationMessage == zhDef {
			a.cfg.NotificationTitle = enTitle
			a.cfg.NotificationMessage = enDef
		}
		if err := a.store.SaveConfig(a.cfg); err != nil {
			return err
		}
		a.rebuildLocked(a.cfg)
	}

	a.state.Locale = a.locale
	a.notifier.SetLocale(a.locale)
	return nil
}

func (a *App) UpdateConfig(cfg config.Config) error {
	if err := cfg.Validate(); err != nil {
		return err
	}

	// Merge with the stored config so fields a client omits (zero values)
	// keep their current setting instead of resetting to defaults. Old
	// frontends and deeplink callers send only the classic five fields.
	a.mu.RLock()
	current := a.cfg
	a.mu.RUnlock()
	cfg = mergeConfigDefaults(current, cfg)

	if err := a.store.SaveConfig(cfg); err != nil {
		return err
	}

	a.mu.Lock()
	defer a.mu.Unlock()
	a.cfg = cfg
	a.paused = false
	a.breakUntil = time.Time{}
	a.rebuildLocked(cfg)
	a.resetStateLocked(string(reminder.StateIdle))

	// Keep the fusion thresholds and tracker in step with the new settings.
	if a.fusion != nil {
		a.fusion.SetConfig(activity.FusionConfig{
			IdleThreshold:        time.Duration(cfg.IdleThresholdSeconds) * time.Second,
			MediaCompensation:    cfg.MediaCompensation,
			MediaCompensationCap: time.Duration(cfg.MediaCompensationCapMinutes) * time.Minute,
		})
	}
	if a.tracker != nil {
		a.tracker.SetExcludedApps(stats.NormalizeExcludedApps(cfg.ExcludedApps))
		a.tracker.SetTracking(cfg.AppTrackingEnabled)
	}

	log.Printf("config updated: remind_after=%dm idle_reset=%dm check_interval=%ds detection_mode=%s", cfg.RemindAfterMinutes, cfg.IdleResetMinutes, cfg.CheckIntervalSeconds, cfg.DetectionMode)
	return nil
}

func (a *App) TestNotification() error {
	a.mu.RLock()
	cfg := a.cfg
	a.mu.RUnlock()
	err := a.notifier.Notify(cfg.NotificationTitle, cfg.NotificationMessage)
	if err != nil {
		a.mu.Lock()
		a.state.NotificationError = err.Error()
		a.mu.Unlock()
	} else {
		a.mu.Lock()
		a.state.NotificationError = ""
		a.mu.Unlock()
	}
	return err
}

func (a *App) EnsureNotificationShortcut() error {
	return a.notifier.EnsureShortcut()
}

func (a *App) NotifyStarted() error {
	err := a.notifier.Notify(
		"DeskTide Started",
		"Running in the system tray. Click the tray icon to open Control Center.",
	)
	if err != nil {
		a.mu.Lock()
		a.state.NotificationError = err.Error()
		a.mu.Unlock()
	}
	return err
}

func (a *App) Pause() Snapshot {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.paused = true
	a.breakUntil = time.Time{}
	a.state.Paused = true
	a.state.OnBreak = false
	a.state.BreakEndsAt = ""
	a.state.Status = statusManualPaused
	a.state.UpdatedAt = time.Now().Format(time.RFC3339)
	return a.state
}

func (a *App) Resume() Snapshot {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.paused = false
	a.breakUntil = time.Time{}
	a.rebuildLocked(a.cfg)
	a.resetStateLocked(string(reminder.StateIdle))
	return a.state
}

func (a *App) Snooze() Snapshot {
	a.mu.Lock()
	defer a.mu.Unlock()
	now := time.Now()
	a.paused = false
	a.breakUntil = now.Add(snoozeDuration)
	a.rebuildLocked(a.cfg)
	a.state.Status = statusBreakMode
	a.state.Paused = false
	a.state.OnBreak = true
	a.state.BreakEndsAt = a.breakUntil.Format(time.RFC3339)
	a.state.IdleSeconds = 0
	a.state.IdleAccumulatedSeconds = 0
	a.state.AccumulatedSeconds = 0
	a.state.RemainingSeconds = int64(time.Duration(a.cfg.RemindAfterMinutes) * time.Minute / time.Second)
	a.state.UpdatedAt = now.Format(time.RFC3339)
	return a.state
}

func (a *App) StartBreak() Snapshot {
	a.mu.Lock()
	defer a.mu.Unlock()
	now := time.Now()
	a.paused = false
	a.breakUntil = now.Add(breakDuration)
	a.rebuildLocked(a.cfg)
	a.state.Status = statusBreakMode
	a.state.Paused = false
	a.state.OnBreak = true
	a.state.BreakEndsAt = a.breakUntil.Format(time.RFC3339)
	a.state.IdleSeconds = 0
	a.state.IdleAccumulatedSeconds = 0
	a.state.AccumulatedSeconds = 0
	a.state.RemainingSeconds = int64(time.Duration(a.cfg.RemindAfterMinutes) * time.Minute / time.Second)
	a.state.UpdatedAt = now.Format(time.RFC3339)
	if err := a.store.AddBreakEvent(now); err != nil {
		log.Printf("failed to update break stats: %v", err)
	}
	return a.state
}

func (a *App) resetStateLocked(status string) {
	a.state.Status = status
	a.state.Paused = a.paused
	a.state.OnBreak = false
	a.state.BreakEndsAt = ""
	a.state.IdleSeconds = 0
	a.state.IdleAccumulatedSeconds = 0
	a.state.AccumulatedSeconds = 0
	a.state.RemainingSeconds = int64(time.Duration(a.cfg.RemindAfterMinutes) * time.Minute / time.Second)
	a.state.Locale = a.locale
	a.notifier.SetLocale(a.locale)
	a.state.UpdatedAt = time.Now().Format(time.RFC3339)
}

func (a *App) rebuildLocked(cfg config.Config) {
	a.engine = reminder.NewEngine(reminder.Config{
		RemindAfter:   time.Duration(cfg.RemindAfterMinutes) * time.Minute,
		IdleReset:     time.Duration(cfg.IdleResetMinutes) * time.Minute,
		PauseAfter:    autoPauseThreshold,
		CheckInterval: time.Duration(cfg.CheckIntervalSeconds) * time.Second,
	})
	a.state.RemindAfterMinutes = cfg.RemindAfterMinutes
	a.state.IdleResetMinutes = cfg.IdleResetMinutes
	a.state.CheckIntervalSeconds = cfg.CheckIntervalSeconds
	a.state.DetectionMode = cfg.DetectionMode
	a.state.IdleThresholdSeconds = cfg.IdleThresholdSeconds
	a.state.MediaCompensation = cfg.MediaCompensation
	a.state.MediaCompensationCapMinutes = cfg.MediaCompensationCapMinutes
	a.state.AppTrackingEnabled = cfg.AppTrackingEnabled
	a.state.AudioDetectionEnabled = cfg.AudioDetectionEnabled
	a.state.ExcludedApps = cfg.ExcludedApps
	a.state.DataRetentionDays = cfg.DataRetentionDays
	a.state.RecordWindowTitles = cfg.RecordWindowTitles
	a.state.NotificationTitle = cfg.NotificationTitle
	a.state.NotificationMessage = cfg.NotificationMessage
	a.state.Theme = config.NormalizeTheme(cfg.Theme)
	a.state.Locale = a.locale
	a.notifier.SetLocale(a.locale)
}

// ConsumeEvents starts the pump-event consumer goroutine. Public because
// main.go runs it alongside Run.
func (a *App) ConsumeEvents() {
	a.consumeEvents()
}

// CollectorHealth returns the background usage-collection state for the
// control center (running, last tick, last flush, last error).
func (a *App) CollectorHealth() CollectorHealth {
	if a.collector == nil {
		return CollectorHealth{Running: false}
	}
	return a.collector.Health()
}

// TrackingHealth reports whether application tracking is enabled and whether
// it has recently flushed successfully. Used by /api/status consumers that
// need to explain a stats gap (for example paused reminder vs broken DB).
func (a *App) TrackingHealth() TrackingHealth {
	a.mu.RLock()
	enabled := a.cfg.AppTrackingEnabled
	interval := a.cfg.CheckIntervalSeconds
	a.mu.RUnlock()
	h := TrackingHealth{Enabled: enabled, CheckIntervalSeconds: interval}
	if a.collector != nil {
		ch := a.collector.Health()
		h.Running = ch.Running
		h.LastTick = ch.LastTick
		h.LastFlush = ch.LastFlush
		h.LastError = ch.LastError
	}
	return h
}

// TrackingHealth is the JSON view of background collection health.
type TrackingHealth struct {
	Enabled              bool   `json:"enabled"`
	Running              bool   `json:"running"`
	CheckIntervalSeconds int    `json:"check_interval_seconds"`
	LastTick             string `json:"last_tick,omitempty"`
	LastFlush            string `json:"last_flush,omitempty"`
	LastError            string `json:"last_error,omitempty"`
}
