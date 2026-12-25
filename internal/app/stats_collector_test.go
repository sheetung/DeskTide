package app

import (
	"errors"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"stand-reminder/internal/activity"
	"stand-reminder/internal/stats"
	"stand-reminder/internal/tracker"
)

// scriptedDetector returns a fixed idle duration (or error), for driving the
// collector/reminder ticks deterministically without Windows input state.
type scriptedDetector struct {
	mu    sync.Mutex
	idle  time.Duration
	err   error
	calls int
}

func (d *scriptedDetector) IdleDuration() (time.Duration, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.calls++
	return d.idle, d.err
}

func (d *scriptedDetector) set(idle time.Duration, err error) {
	d.mu.Lock()
	d.idle, d.err = idle, err
	d.mu.Unlock()
}

// newTestApp builds a real App on a throwaway DB with scripted detector and a
// fixed clock/zone. It does not start Windows pump or reminder loop.
func newTestApp(t *testing.T, detection ActivityDetector) (*App, *AppStoreBridge) {
	t.Helper()
	application, err := New(filepath.Join(t.TempDir(), "app.db"), "test")
	if err != nil {
		t.Fatalf("app.New: %v", err)
	}
	// Replace the detector seam before any tick.
	application.detector = detection
	t.Cleanup(func() { _ = application.store.Close() })
	bridge := &AppStoreBridge{a: application, t: t}
	return application, bridge
}

// AppStoreBridge exposes the test-visible app store for assertions without
// adding exported test-only methods to App.
type AppStoreBridge struct {
	a *App
	t *testing.T
}

func (b *AppStoreBridge) store() *stats.AppStore { return b.a.appStore }

func (b *AppStoreBridge) usage(day string) []stats.AppUsageRow {
	rows, err := b.a.appStore.Usage(day)
	if err != nil {
		b.t.Fatalf("usage(%s): %v", day, err)
	}
	return rows
}

func (b *AppStoreBridge) flush() {
	if err := b.a.appStore.Flush(); err != nil {
		b.t.Fatalf("flush: %v", err)
	}
}

// TestCollectorKeepsTrackingWhileReminderPaused is the core phase-2 guarantee:
// pausing the reminder must not stop application-usage collection or flush.
func TestCollectorKeepsTrackingWhileReminderPaused(t *testing.T) {
	loc := time.FixedZone("CST", 36000)
	clock := time.Date(2026, 3, 10, 9, 0, 0, 0, loc)
	det := &scriptedDetector{idle: 10 * time.Second}
	app, _ := newTestApp(t, det)
	app.now = func() time.Time { return clock }
	app.cfg.AppTrackingEnabled = true
	app.tracker.SetTracking(true)

	// User is active in an app while the reminder is manually paused.
	app.Pause()

	c := newStatsCollector(app)
	c.now = app.now
	first := time.Date(2026, 3, 10, 9, 0, 0, 0, loc)
	event := activity.Event{
		Kind:       activity.KindForeground,
		At:         first.UnixNano(),
		Foreground: activity.ForegroundInfo{ExeName: "code.exe", DisplayName: "VS Code", Executable: `C:\code.exe`, PID: 1},
	}
	app.applyEvent(event)

	var lastFlush, lastHeartbeat, lastPrune time.Time
	clock = first
	for i := 0; i < 6; i++ {
		c.tick(clock, &lastFlush, &lastHeartbeat, &lastPrune)
		clock = clock.Add(5 * time.Second)
	}
	// 30s active interval may still be held behind the tracker's one-session
	// delivery lag; end the session and flush explicitly as shutdown would.
	app.tracker.Flush(clock.Add(-time.Second))
	app.appStore.Flush()

	usage := app.appStore
	rows, err := usage.Usage("2026-03-10")
	if err != nil {
		t.Fatalf("usage: %v", err)
	}
	if len(rows) != 1 || rows[0].AppKey != "code.exe" || rows[0].ForegroundSecs < 25 {
		t.Fatalf("paused reminder still must record usage, got %+v", rows)
	}
	// Reminder pause must remain untouched by the collector.
	if !app.Snapshot().Paused {
		t.Fatal("collector must not clear reminder pause")
	}
	_ = app.Snapshot().Status
}

// TestCollectorTicksContinueWhileReminderBreak verifies the same for break
// windows: reminderTick's break handler only updates reminder state, while a
// collector tick keeps the tracker session alive and flushing.
func TestCollectorTicksContinueDuringBreak(t *testing.T) {
	loc := time.FixedZone("CST", 36000)
	clock := time.Date(2026, 3, 10, 10, 0, 0, 0, loc)
	det := &scriptedDetector{idle: 10 * time.Second}
	app, _ := newTestApp(t, det)
	app.now = func() time.Time { return clock }

	// Break is active in the future relative to the clock.
	app.mu.Lock()
	app.breakUntil = clock.Add(10 * time.Minute)
	app.mu.Unlock()

	first := time.Date(2026, 3, 10, 10, 0, 0, 0, loc)
	app.applyEvent(activity.Event{
		Kind:       activity.KindForeground,
		At:         first.UnixNano(),
		Foreground: activity.ForegroundInfo{ExeName: "notepad.exe", DisplayName: "Notepad"},
	})
	c := newStatsCollector(app)
	c.now = app.now
	var lf, lh, lp time.Time
	for i := 0; i < 6; i++ {
		c.tick(clock, &lf, &lh, &lp)
		clock = clock.Add(5 * time.Second)
	}
	app.tracker.Flush(clock)
	if err := app.appStore.Flush(); err != nil {
		t.Fatalf("flush: %v", err)
	}
	rows, err := app.appStore.Usage("2026-03-10")
	if err != nil {
		t.Fatalf("usage: %v", err)
	}
	if len(rows) != 1 || rows[0].ForegroundSecs < 20 {
		t.Fatalf("break must not stop usage collection, got %+v", rows)
	}
	// Break state is still intact on the app.
	if !app.Snapshot().OnBreak && app.breakUntil.IsZero() {
		t.Fatal("collector must not consume/clear reminder break")
	}
}

// TestCollectorRecordsFlushAndHeartbeatHealth checks health reporting: a
// successful tick records last tick/flush, a SIGILL-style idle failure records
// last error without stopping the loop.
func TestCollectorRecordsFlushAndHeartbeatHealth(t *testing.T) {
	loc := time.FixedZone("CST", 36000)
	clock := time.Date(2026, 3, 10, 9, 0, 0, 0, loc)
	det := &scriptedDetector{idle: 10 * time.Second}
	app, _ := newTestApp(t, det)
	app.now = func() time.Time { return clock }

	c := newStatsCollector(app)
	c.now = func() time.Time { return clock }
	var lf, lh, lp time.Time
	// First tick: flush initial, heartbeat initial.
	c.tick(clock, &lf, &lh, &lp)
	h := c.Health()
	if h.LastTick == "" || h.LastFlush == "" {
		t.Fatalf("health after tick: %+v", h)
	}
	if h.LastError != "" {
		t.Fatalf("unexpected error: %q", h.LastError)
	}

	// Idle read failures must be recorded but not stop future ticks.
	det.set(0, errors.New("input unavailable"))
	c.tick(clock.Add(5*time.Second), &lf, &lh, &lp)
	h = c.Health()
	if h.LastError == "" {
		t.Fatal("idle error must surface in health")
	}
	det.set(10*time.Second, nil)
	lf = time.Time{} // force a successful flush path to clear the recorded error
	c.tick(clock.Add(10*time.Second), &lf, &lh, &lp)
	if c.Health().LastError != "" {
		t.Fatalf("error must clear after successful tick, got %q", c.Health().LastError)
	}
}

// TestCollectorRetriesFailedFlush keeps an intentionally invalid pending row so
// the first flush fails; the collector records the error and retries on the
// next eligible tick instead of advancing its flush window past the batch.
func TestCollectorRetriesFailedFlush(t *testing.T) {
	loc := time.FixedZone("CST", 36000)
	clock := time.Date(2026, 3, 10, 9, 0, 0, 0, loc)
	det := &scriptedDetector{idle: 10 * time.Second}
	app, _ := newTestApp(t, det)
	app.now = func() time.Time { return clock }

	start := clock.Add(-time.Minute)
	app.appStore.Record("bad.exe", "Bad", "", 1, start, start.Add(30*time.Second), "not_a_session_type")

	c := newStatsCollector(app)
	c.now = app.now
	lf := time.Time{}
	var lh, lp time.Time
	c.tick(clock, &lf, &lh, &lp)
	if c.Health().LastError == "" {
		t.Fatal("flush should have been attempted")
	}
	h := c.Health()
	if h.LastError == "" {
		t.Fatal("failed flush must be reported in health")
	}
	if app.appStore.PendingCount() != 1 {
		t.Fatalf("failed batch must remain queued, pending=%d", app.appStore.PendingCount())
	}
	if c.Health().LastFlush != "" {
		t.Fatalf("last flush must not advance on failure: %+v", c.Health())
	}

	// A minute later the collector tries again (lastFlush did not move); this
	// only advances when a flush succeeds.
	lf2 := clock.Add(-stats.FlushInterval)
	before := app.appStore.PendingCount()
	c.tick(clock.Add(stats.FlushInterval), &lf2, &lh, &lp)
	if app.appStore.PendingCount() != before {
		t.Fatalf("retry must not drop the batch: before=%d after=%d", before, app.appStore.PendingCount())
	}
}

// TestCollectorStopBeforeStartDoesNotBlock covers Shutdown racing Run: Stop
// must return immediately when the collector never started, and a later Start
// must not run a tick.
func TestCollectorStopBeforeStartDoesNotBlock(t *testing.T) {
	app, _ := newTestApp(t, &scriptedDetector{idle: 0})
	c := newStatsCollector(app)

	done := make(chan struct{})
	go func() {
		c.Stop()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Stop blocked for unstarted collector")
	}

	// A start after stop must exit immediately without touching the store
	// (the App may already be shut down).
	c.Start()
	select {
	case <-c.done:
	case <-time.After(2 * time.Second):
		t.Fatal("collector started after Stop did not exit")
	}
}

// TestRunStopsStatsLoopOnShutdown ensures Run's background collector goroutine
// terminates when the reminder loop returns and Shutdown runs. A stub after
// seam drives the reminder loop for a few ticks then exits via a timer stop.
func TestRunAndQuitStopBothLoops(t *testing.T) {
	loc := time.FixedZone("CST", 36000)
	clock := time.Date(2026, 3, 10, 9, 0, 0, 0, loc)
	det := &scriptedDetector{idle: 10 * time.Second}
	app, _ := newTestApp(t, det)
	app.now = func() time.Time { return clock }
	app.cfg.CheckIntervalSeconds = 1 // seconds; loop interval for tests

	runDone := make(chan struct{})
	go func() {
		app.Run()
		close(runDone)
	}()

	// Wait until the collector starts ticking.
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if app.collector.Health().LastTick != "" {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if app.collector.Health().LastTick == "" {
		t.Fatal("collector never ticked")
	}

	// Quit wakes the reminder loop; Run then stops the collector too.
	app.Quit()
	select {
	case <-runDone:
	case <-time.After(3 * time.Second):
		t.Fatal("Run did not return after Quit")
	}
	if app.collector.Health().Running {
		t.Fatal("collector still running after Run returned")
	}
}

// TestTrackerSnapshotSchedulerRaceSanity is a small concurrency smoke test:
// foreground events and collector ticks run together against the same App
// (meaningful under -race where supported).
func TestTrackerSnapshotSchedulerRaceSanity(t *testing.T) {
	loc := time.FixedZone("CST", 36000)
	clock := time.Date(2026, 3, 10, 9, 0, 0, 0, loc)
	det := &scriptedDetector{idle: 10 * time.Second}
	app, _ := newTestApp(t, det)
	app.now = func() time.Time { return clock }
	app.tracker.SetTracking(true)

	c := newStatsCollector(app)
	var lf, lh, lp time.Time
	var wg sync.WaitGroup
	stop := make(chan struct{})
	wg.Add(2)
	go func() {
		defer wg.Done()
		names := []string{"code.exe", "msedge.exe", "notepad.exe"}
		i := 0
		for {
			select {
			case <-stop:
				return
			default:
			}
			at := clock.Add(time.Duration(i) * time.Second)
			app.applyEvent(activity.Event{
				Kind: activity.KindForeground,
				At:   at.UnixNano(),
				Foreground: activity.ForegroundInfo{
					ExeName:     names[i%len(names)],
					DisplayName: names[i%len(names)],
				},
			})
			i++
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < 40; i++ {
			c.tick(clock.Add(time.Duration(i)*5*time.Second), &lf, &lh, &lp)
		}
	}()
	time.Sleep(100 * time.Millisecond)
	close(stop)
	// Event goroutine may still be in its next iteration; wait with a bound.
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("concurrency smoke test did not finish")
	}
	app.tracker.Flush(clock.Add(time.Hour))
	_ = app.appStore.Flush()
}

// ensure tracker import stays used if helper set changes in future edits.
var _ = tracker.NoiseFloor
