package main

import (
	"log"
	"os"

	"desktide/internal/app"
	"desktide/internal/appdir"
	"desktide/internal/deeplink"
	"desktide/internal/desktop"
	"desktide/internal/ipc"
	"desktide/internal/protocol"
	"desktide/internal/tray"
)

// CurrentVersion can be overridden by the release build linker.
var CurrentVersion = "v0.8.0"

func main() {
	log.SetFlags(log.LstdFlags | log.Lmicroseconds)

	if action, ok := protocol.ParseActionArg(os.Args[1:]); ok {
		if err := deeplink.ForwardAction(action); err != nil {
			log.Printf("deeplink action %q failed: %v", action, err)
		}
		return
	}

	// A second launch must not start another reminder engine over the same
	// database. Hand the request to the running instance and exit.
	if !desktop.AcquireSingleInstance() {
		if err := deeplink.ForwardAction("open"); err != nil {
			log.Printf("failed to raise the running instance: %v", err)
		}
		return
	}

	if err := deeplink.RegisterCurrentExecutable(); err != nil {
		log.Printf("failed to register deeplink handler: %v", err)
	}

	// Data lives in %LOCALAPPDATA%\DeskTide; DESKTIDE_DB overrides it for tests.
	dbPath, err := appdir.Resolve()
	if err != nil {
		log.Fatalf("failed to resolve data directory: %v", err)
	}
	log.Printf("database: %s", dbPath)

	application, err := app.New(dbPath, CurrentVersion)
	if err != nil {
		log.Fatalf("failed to start app: %v", err)
	}

	go application.Run()
	go application.ConsumeEvents()

	go func() {
		log.Printf("desktop IPC ready on local named pipe")
		if err := ipc.Listen(application); err != nil {
			log.Fatalf("desktop IPC failed: %v", err)
		}
	}()

	application.SetControlCenterURL(protocol.OpenURL)
	go func() {
		if err := application.EnsureNotificationShortcut(); err != nil {
			log.Printf("notification shortcut registration: %v", err)
		}
	}()
	go func() {
		if err := application.NotifyStarted(); err != nil {
			log.Printf("failed to send startup notification: %v", err)
		}
	}()

	if err := tray.Run(application.Locale, func() tray.StateInfo {
		s := application.Snapshot()
		return tray.StateInfo{
			Status:             s.Status,
			IdleSeconds:        s.IdleSeconds,
			AccumulatedSeconds: s.AccumulatedSeconds,
			RemainingSeconds:   s.RemainingSeconds,
			OnBreak:            s.OnBreak,
			Paused:             s.Paused,
		}
	}); err != nil {
		log.Printf("tray exited with error: %v", err)
	}

	// Graceful shutdown
	log.Println("shutting down...")
	if err := desktop.Close(); err != nil {
		log.Printf("closing control center: %v", err)
	}
	application.Shutdown()
	log.Println("shutdown complete")
}
