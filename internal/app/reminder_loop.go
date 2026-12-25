package app

import (
	"log"
	"time"

	"stand-reminder/internal/activity"
	"stand-reminder/internal/config"
	"stand-reminder/internal/reminder"
	"stand-reminder/internal/stats"
)

// runReminderLoop is the reminder half of the old monolithic App.Run: it
// advances the sedentary state machine, sends notifications and records the
// reminder/work/break/idle dashboard series. It does not collect application
// sessions — the statsCollector does that on its own goroutine — so taking a
// pause or a break here never stops usage tracking.
func (a *App) runReminderLoop() {
	var lastTick time.Time
	for {
		now := a.now()
		a.mu.Lock()
		interval := time.Duration(a.cfg.CheckIntervalSeconds) * time.Second
		if interval <= 0 {
			interval = 5 * time.Second
		}
		engine := a.engine
		cfg := a.cfg
		paused := a.paused
		breakUntil := a.breakUntil
		// Measured time since the previous tick keeps accumulation honest
		// when ticks run late; a gap larger than one interval counts at most
		// one interval — suspend time is handled by resume events.
		elapsed := interval
		if !lastTick.IsZero() {
			if since := now.Sub(lastTick); since > 0 && since < interval {
				elapsed = since
			} else if since >= interval {
				elapsed = interval
			}
		}
		lastTick = now
		a.mu.Unlock()

		if !breakUntil.IsZero() {
			a.handleBreakTick(now, breakUntil, cfg, interval)
		} else if paused {
			a.handlePausedTick(now, interval)
		} else {
			a.reminderTick(now, engine, cfg, elapsed, interval)
		}

		select {
		case <-a.quit:
			return
		case <-a.wait(interval):
		}
	}
}

func (a *App) wait(d time.Duration) <-chan time.Time {
	if a.after != nil {
		return a.after(d)
	}
	return time.After(d)
}

// handleBreakTick advances an active break window. Break seconds are attributed
// to the reminder dashboard series only; app usage is unaffected because the
// collector is a separate loop.
func (a *App) handleBreakTick(now, breakUntil time.Time, cfg config.Config, interval time.Duration) {
	a.mu.Lock()
	if now.Before(breakUntil) {
		a.state.Status = statusBreakMode
		a.state.Paused = false
		a.state.OnBreak = true
		a.state.BreakEndsAt = breakUntil.Format(time.RFC3339)
		a.state.UpdatedAt = now.Format(time.RFC3339)
		a.mu.Unlock()
		if err := a.store.AddDuration(now, stats.CategoryBreak, interval); err != nil {
			log.Printf("failed to update break stats: %v", err)
		}
		return
	}

	// Break finished: park the reminder in manual pause until the user resumes
	// or config changes. This only affects reminder state.
	a.breakUntil = time.Time{}
	a.paused = true
	a.rebuildLocked(cfg)
	a.resetStateLocked(statusManualPaused)
	a.mu.Unlock()
}

func (a *App) handlePausedTick(now time.Time, interval time.Duration) {
	a.mu.Lock()
	a.state.Status = statusManualPaused
	a.state.Paused = true
	a.state.OnBreak = false
	a.state.BreakEndsAt = ""
	a.state.UpdatedAt = now.Format(time.RFC3339)
	a.mu.Unlock()
	if err := a.store.AddDuration(now, stats.CategoryPaused, interval); err != nil {
		log.Printf("failed to update paused stats: %v", err)
	}
}

func (a *App) reminderTick(now time.Time, engine *reminder.Engine, cfg config.Config, elapsed, interval time.Duration) {
	idle, err := a.detector.IdleDuration()
	if err != nil {
		log.Printf("failed to read input state: %v", err)
		return
	}

	// Read the fused activity snapshot produced by the collector / pump.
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
	a.snapshotMu.Unlock()

	// Optional audio evidence for the reminder's smart mode. The collector has
	// its own audio query for app usage; this one only decides presence.
	if cfg.AudioDetectionEnabled && cfg.MediaCompensation && idle >= fusionIdle(cfg) && !snap.SessionLocked && !snap.SystemSleep {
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
		}
	}

	// The detection mode turns the fused snapshot into engine input:
	// classic passes raw input idle through, smart lets passive use cover
	// silence, lenient counts any witnessed session.
	mode := reminder.NormalizeMode(cfg.DetectionMode)
	presence := reminder.DetectPresence(mode, snap, state, fusionIdle(cfg))
	result := engine.Update(presence.EffectiveIdle, elapsed)
	if presence.Present {
		// Present-but-idle: the engine saw a pause threshold but the fused
		// evidence says the user is still here. Keep accumulating by treating
		// the tick as active work.
		result = engine.Update(0, elapsed)
	}

	a.mu.Lock()
	a.state.Status = string(result.State)
	a.state.Paused = false
	a.state.OnBreak = false
	a.state.BreakEndsAt = ""
	a.state.IdleSeconds = int64(idle / time.Second)
	a.state.AccumulatedSeconds = int64(result.Accumulated / time.Second)
	if result.State == reminder.StateIdle || result.State == reminder.StateIdleReset {
		a.state.IdleAccumulatedSeconds += int64(elapsed / time.Second)
	}
	a.state.RemainingSeconds = int64(result.Remaining / time.Second)
	a.state.UpdatedAt = now.Format(time.RFC3339)
	if result.State == reminder.StateIdleReset || result.State == reminder.StateReminderTriggered {
		a.state.AccumulatedSeconds = 0
		a.state.RemainingSeconds = int64(time.Duration(cfg.RemindAfterMinutes) * time.Minute / time.Second)
	}
	a.mu.Unlock()

	// Reminder dashboard series follow the engine's attribution rather than
	// the state name alone: reminder-triggered stretches count as work, and
	// idle-reset stretches count as idle. Application usage is tracked
	// separately by the collector from tracker sessions.
	if result.Worked > 0 {
		if err := a.store.AddDuration(now, stats.CategoryWork, result.Worked); err != nil {
			log.Printf("failed to update active stats: %v", err)
		}
	}
	if result.Idled > 0 {
		if err := a.store.AddDuration(now, stats.CategoryIdle, result.Idled); err != nil {
			log.Printf("failed to update idle stats: %v", err)
		}
	}

	switch result.State {
	case reminder.StateReminderTriggered:
		log.Printf("reminder triggered: active_duration=%s", result.PreviousAccumulated.Round(time.Second))
		if err := a.store.AddReminder(now); err != nil {
			log.Printf("failed to update reminder stats: %v", err)
		}
		if err := a.notifier.Notify(cfg.NotificationTitle, cfg.NotificationMessage); err != nil {
			log.Printf("failed to send notification: %v", err)
			a.mu.Lock()
			a.state.NotificationError = err.Error()
			a.mu.Unlock()
		} else {
			a.mu.Lock()
			a.state.NotificationError = ""
			a.mu.Unlock()
		}
	case reminder.StateIdleReset:
		log.Printf("idle reset: idle=%s previous_accumulated=%s", idle.Round(time.Second), result.PreviousAccumulated.Round(time.Second))
		if err := a.store.AddIdleReset(now); err != nil {
			log.Printf("failed to update idle reset stats: %v", err)
		}
	}
	_ = interval
}
