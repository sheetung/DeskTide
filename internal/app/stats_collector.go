package app

import (
	"log"
	"sync"
	"time"

	"stand-reminder/internal/activity"
	"stand-reminder/internal/stats"
)

// statsCollector owns application-usage collection: it samples the fused
// activity snapshot on the configured cadence, feeds the tracker, batches
// session writes into SQLite, writes the crash-recovery heartbeat and runs the
// daily retention prune. It never looks at reminder pause/break state.
//
// Before phase 2 this work lived inside App.Run(), so taking a break or
// pausing the reminder also skipped tracker ticks. The collector now runs on
// its own goroutine and its own ticker.
type statsCollector struct {
	app *App

	// stopCh is closed by Stop to end the loop; done is closed when the loop
	// has fully returned. started guards Stop against an unstarted collector.
	stopOnce sync.Once
	stopCh   chan struct{}
	done     chan struct{}
	started  bool

	// Health, guarded by mu.
	mu        sync.Mutex
	running   bool
	lastTick  time.Time
	lastFlush time.Time
	lastError string
	lastErrAt time.Time

	// Seams for tests; nil falls back to App/time defaults.
	now      func() time.Time
	after    func(time.Duration) <-chan time.Time
	detector ActivityDetector
}

// CollectorHealth is the externally visible state of background collection.
type CollectorHealth struct {
	Running   bool   `json:"running"`
	LastTick  string `json:"last_tick,omitempty"`
	LastFlush string `json:"last_flush,omitempty"`
	LastError string `json:"last_error,omitempty"`
}

func newStatsCollector(app *App) *statsCollector {
	return &statsCollector{
		app:    app,
		stopCh: make(chan struct{}),
		done:   make(chan struct{}),
	}
}

// intervals used by the collector loop.
const (
	collectorHeartbeatInterval = 30 * time.Second
	collectorPruneInterval     = 24 * time.Hour
)

// Start launches the collection loop exactly once and returns immediately.
func (c *statsCollector) Start() {
	c.mu.Lock()
	if c.started {
		c.mu.Unlock()
		return
	}
	c.started = true
	c.running = true
	c.mu.Unlock()
	go c.loop()
}

// Stop asks the loop to finish and waits for it. Safe to call multiple times
// and safe even when the collector was never started (for example in tests or
// when the process shuts down before Run reaches the stats goroutine).
func (c *statsCollector) Stop() {
	c.stopOnce.Do(func() { close(c.stopCh) })
	c.mu.Lock()
	started := c.started
	c.mu.Unlock()
	if started {
		<-c.done
	}
}

// Health returns a snapshot of the collector's observable status.
func (c *statsCollector) Health() CollectorHealth {
	c.mu.Lock()
	defer c.mu.Unlock()
	h := CollectorHealth{Running: c.running, LastError: c.lastError}
	if !c.lastTick.IsZero() {
		h.LastTick = c.lastTick.Format(time.RFC3339)
	}
	if !c.lastFlush.IsZero() {
		h.LastFlush = c.lastFlush.Format(time.RFC3339)
	}
	return h
}

func (c *statsCollector) clock() time.Time {
	if c.now != nil {
		return c.now()
	}
	if c.app.now != nil {
		return c.app.now()
	}
	return time.Now()
}

func (c *statsCollector) wait(d time.Duration) <-chan time.Time {
	if c.after != nil {
		return c.after(d)
	}
	if c.app.after != nil {
		return c.app.after(d)
	}
	return time.After(d)
}

// loop is the collector's heartbeat: one tick per configured check interval.
// Stop is honoured between ticks (and before the first wait), so shutdown is
// bounded by one interval unless the tick itself is blocked in SQLite.
func (c *statsCollector) loop() {
	defer func() {
		c.mu.Lock()
		c.running = false
		c.mu.Unlock()
		close(c.done)
	}()

	var lastPrune time.Time
	var lastHeartbeat time.Time
	lastFlush := c.clock()

	for {
		// Honour a stop that arrived before the first tick (shutdown racing
		// the stats goroutine start): do not touch SQLite after Stop returns.
		select {
		case <-c.stopCh:
			return
		default:
		}

		now := c.clock()
		// 1. Run one sample tick: idle read, fusion, tracker, flush, prune,
		// heartbeat. Errors are recorded on the collector and never stop it.
		interval := c.tick(now, &lastFlush, &lastHeartbeat, &lastPrune)

		// 2. Wait for the next interval or a stop request.
		select {
		case <-c.stopCh:
			return
		case <-c.wait(interval):
		}
	}
}

// tick is the per-interval sample, exposed in-package so tests can drive it
// without goroutines or wall-clock sleeps. It returns the sleep interval.
func (c *statsCollector) tick(now time.Time, lastFlush, lastHeartbeat, lastPrune *time.Time) time.Duration {
	a := c.app
	a.mu.RLock()
	cfg := a.cfg
	interval := time.Duration(cfg.CheckIntervalSeconds) * time.Second
	a.mu.RUnlock()
	if interval <= 0 {
		interval = 5 * time.Second
	}

	c.mu.Lock()
	c.lastTick = now
	c.mu.Unlock()

	// Retention prune at most daily; config read from the live snapshot.
	if lastPrune.IsZero() || now.Sub(*lastPrune) >= collectorPruneInterval {
		*lastPrune = now
		if cfg.DataRetentionDays > 0 && a.appStore != nil {
			if err := a.appStore.Prune(cfg.DataRetentionDays); err != nil {
				c.fail("prune", err)
			}
		}
	}

	// Heartbeat every 30s so an abnormal exit loses at most that much.
	if a.tracker != nil && a.appStore != nil && (lastHeartbeat.IsZero() || now.Sub(*lastHeartbeat) >= collectorHeartbeatInterval) {
		*lastHeartbeat = now
		c.saveHeartbeat(now)
	}

	det := c.detector
	if det == nil {
		det = a.detector
	}
	idle, err := det.IdleDuration()
	if err != nil {
		c.fail("read input state", err)
		log.Printf("failed to read input state: %v", err)
		return interval
	}

	// Sample the Windows-fed activity state under snapshotMu, then classify.
	a.snapshotMu.Lock()
	snap := activity.ActivitySnapshot{
		Timestamp:       now,
		IdleDuration:    idle,
		InputValid:      true,
		ForegroundApp:   a.fg.AppKey(),
		ForegroundPID:   a.fg.PID,
		ForegroundHWND:  a.fg.HWND,
		ExecutablePath:  a.fg.Executable,
		WindowTitle:     a.fg.Title,
		WindowMinimized: a.fg.Minimized,
		ScreenOn:        !a.screenKnown || a.screenOn,
		ScreenKnown:     a.screenKnown,
		SessionLocked:   a.sysLocked,
		SystemSleep:     a.sysSleep,
	}
	state := a.fusion.Classify(snap, now)

	// Optional audio source: only queried when input is quiet, media
	// compensation is on, and the user is not locked/suspended. It is
	// passive-use evidence for the foreground app only.
	if cfg.AudioDetectionEnabled && cfg.MediaCompensation && idle >= fusionIdle(cfg) &&
		!snap.SystemSleep && !snap.SessionLocked {
		// COM/WASAPI walk can take tens of ms; keep snapshotMu released while
		// it runs, then re-acquire to store the evidence.
		a.snapshotMu.Unlock()
		audio := activity.ReadAudioActivity()
		if audio.Active {
			a.snapshotMu.Lock()
			snap.AudioActive = true
			snap.MediaPlaying = true
			if audio.SourceExe != "" {
				snap.MediaApp = baseName(audio.SourceExe)
			}
			state = a.fusion.Classify(snap, now)
			a.snapshotMu.Unlock()
		} else {
			a.snapshotMu.Lock()
		}
	}
	sysSleep, sysLocked := a.sysSleep, a.sysLocked
	pumpMissing := a.pump == nil
	a.snapshotMu.Unlock()

	// Feed the tracker each tick; it decides when a session ends (lock,
	// suspend, away) and reclassifies interactive vs passive.
	if a.tracker != nil && cfg.AppTrackingEnabled {
		a.tracker.OnTick(state, now, now.Add(-idle))
	}

	// Poll fallback when no event pump is running: re-read the foreground
	// window each tick so app tracking still works. This must happen before
	// OnTick so a new window gets the tick's state; when the pump is present
	// foreground switches arrive through applyEvent instead.
	if pumpMissing && cfg.AppTrackingEnabled && !sysSleep && !sysLocked {
		if info, ok := activity.ReadForeground(); ok && info.AppKey() != "" {
			a.snapshotMu.Lock()
			changed := info.AppKey() != a.fg.AppKey() || a.fg.HWND == 0
			if changed {
				a.fg = info
				a.fgAt = now
			}
			a.snapshotMu.Unlock()
			if changed && a.tracker != nil {
				a.tracker.OnForeground(info, now, now.Add(-idle))
			}
		}
	}

	// Batched persistence: flush pending sessions every FlushInterval.
	if lastFlush.IsZero() || now.Sub(*lastFlush) >= stats.FlushInterval {
		if a.appStore != nil {
			if err := a.appStore.Flush(); err != nil {
				c.fail("flush", err)
				log.Printf("app store flush: %v", err)
				// Keep *lastFlush unchanged so the next tick retries; the store
				// has re-queued the whole uncommitted batch.
			} else {
				*lastFlush = now
				c.clearError()
				c.mu.Lock()
				c.lastFlush = now
				c.mu.Unlock()
			}
		} else {
			*lastFlush = now
		}
	}
	return interval
}

// saveHeartbeat persists the currently open session for crash recovery. An
// error here is surfaced via the collector health but never interrupts ticks.
func (c *statsCollector) saveHeartbeat(at time.Time) {
	a := c.app
	open := a.tracker.OpenSession()
	if open == nil {
		if err := a.appStore.SaveOpenSession(nil); err != nil {
			c.fail("heartbeat", err)
		}
		return
	}
	err := a.appStore.SaveOpenSession(&stats.OrphanedSession{
		AppKey:     open.AppKey,
		Name:       open.Name,
		Exe:        open.Exe,
		PID:        open.PID,
		Start:      open.Start,
		Heartbeat:  at,
		SessionTyp: string(open.Type),
	})
	if err != nil {
		c.fail("heartbeat", err)
	}
}

func (c *statsCollector) fail(op string, err error) {
	c.mu.Lock()
	c.lastError = op + ": " + err.Error()
	c.lastErrAt = c.clock()
	c.mu.Unlock()
}

func (c *statsCollector) clearError() {
	c.mu.Lock()
	c.lastError = ""
	c.mu.Unlock()
}

// runStatsLoop is the App-side entry for the background census: it creates the
// collector when tracking was initialized and waits until it stops. Called on
// its own goroutine by Run so reminder pause/break never blocks it.
func (a *App) runStatsLoop() {
	if a.collector == nil {
		return
	}
	a.collector.Start()
	<-a.collector.done
}
