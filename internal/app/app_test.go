package app

import (
	"testing"
	"time"

	"stand-reminder/internal/activity"
	"stand-reminder/internal/config"
)

// A classic five-field payload (deeplinks, old frontends) must not reset the
// activity-tracking settings: omitted fields keep their stored values.
func TestMergeConfigDefaultsPreservesNewSettings(t *testing.T) {
	current := config.Default()
	current.DetectionMode = "smart"
	current.IdleThresholdSeconds = 90
	current.MediaCompensation = false
	current.AppTrackingEnabled = true
	current.AudioDetectionEnabled = true
	current.ExcludedApps = "spotify.exe"
	current.DataRetentionDays = 30

	incoming := config.Config{
		RemindAfterMinutes:   30,
		IdleResetMinutes:     3,
		CheckIntervalSeconds: 2,
		NotificationTitle:    "T",
		NotificationMessage:  "M",
		// Everything else zero — as an old client would send it.
	}

	merged := mergeConfigDefaults(current, incoming)

	if merged.DetectionMode != "smart" {
		t.Fatalf("detection mode reset: %q", merged.DetectionMode)
	}
	if merged.IdleThresholdSeconds != 90 {
		t.Fatalf("idle threshold reset: %d", merged.IdleThresholdSeconds)
	}
	if merged.MediaCompensation != false {
		t.Fatal("explicit false must stay false")
	}
	if merged.ExcludedApps != "spotify.exe" {
		t.Fatalf("excluded apps reset: %q", merged.ExcludedApps)
	}
	if merged.DataRetentionDays != 30 {
		t.Fatalf("retention reset: %d", merged.DataRetentionDays)
	}
	// Explicit fields always win.
	if merged.RemindAfterMinutes != 30 {
		t.Fatalf("explicit field lost: %d", merged.RemindAfterMinutes)
	}
}

func TestMergeConfigDefaultsExplicitValuesWin(t *testing.T) {
	current := config.Default()
	incoming := config.Default()
	incoming.DetectionMode = "lenient"
	incoming.IdleThresholdSeconds = 300

	merged := mergeConfigDefaults(current, incoming)
	if merged.DetectionMode != "lenient" || merged.IdleThresholdSeconds != 300 {
		t.Fatalf("explicit values must win: %+v", merged)
	}
}

// A logoff ends the current session, but it is not a lock: the workstation
// might stay unlocked afterwards, and a stale locked flag would stick until
// an unlock event that may never arrive.
func TestApplyEventLogoffDoesNotMarkLocked(t *testing.T) {
	app := &App{}
	app.applyEvent(activity.Event{Kind: activity.KindLogoff, At: time.Now().UnixNano()})
	if app.sysLocked {
		t.Fatal("logoff must not set sysLocked")
	}
}

// After a logoff the next session must not inherit a locked state from the
// previous one; locking and then logging off should leave sysLocked clear.
func TestApplyEventLogoffAfterLockClearsLocked(t *testing.T) {
	app := &App{}
	app.applyEvent(activity.Event{Kind: activity.KindLock, At: time.Now().UnixNano()})
	if !app.sysLocked {
		t.Fatal("lock must set sysLocked")
	}
	app.applyEvent(activity.Event{Kind: activity.KindLogoff, At: time.Now().UnixNano()})
	if app.sysLocked {
		t.Fatal("logoff must clear sysLocked")
	}
}

// A real lock still marks the session as locked and only unlock clears it.
func TestApplyEventLockSetsAndUnlockClears(t *testing.T) {
	app := &App{}
	app.applyEvent(activity.Event{Kind: activity.KindLock, At: time.Now().UnixNano()})
	if !app.sysLocked {
		t.Fatal("lock must set sysLocked")
	}
	app.applyEvent(activity.Event{Kind: activity.KindUnlock, At: time.Now().UnixNano()})
	if app.sysLocked {
		t.Fatal("unlock must clear sysLocked")
	}
}
