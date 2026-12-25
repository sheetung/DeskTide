//go:build windows

package web

import (
	"encoding/json"
	"path/filepath"
	"testing"

	"desktide/internal/app"
)

// newWebTestApp builds a real App over a throwaway database without starting
// the reminder loop or the Windows event pump beyond what app.New does.
func newWebTestApp(t *testing.T) (*app.App, *Server) {
	t.Helper()
	application, err := app.New(filepath.Join(t.TempDir(), "web-rpc.db"), "test")
	if err != nil {
		t.Fatalf("app.New: %v", err)
	}
	t.Cleanup(application.Shutdown)
	return application, NewServer(application)
}

func decodeBody(t *testing.T, raw json.RawMessage, target any) {
	t.Helper()
	if err := json.Unmarshal(raw, target); err != nil {
		t.Fatalf("decode response body %s: %v", raw, err)
	}
}

// TestAppUsageRangeParams checks the RPC range validation and empty-store
// responses for the new endpoints.
func TestAppUsageRangeParams(t *testing.T) {
	_, server := newWebTestApp(t)

	cases := []struct {
		path   string
		status int
	}{
		{"/api/app-usage", 200},
		{"/api/app-usage?from=2026-03-09&to=2026-03-10", 200},
		{"/api/app-usage?date=2026-03-10", 200},
		{"/api/app-usage?from=2026-03-10&to=2026-03-09", 400},
		{"/api/app-usage?date=not-a-date", 400},
		{"/api/app-usage?from=2026-02-30&to=2026-03-01", 400},
		{"/api/app-usage/summary", 200},
		{"/api/app-usage/summary?from=2026-03-09&to=2026-03-10", 200},
		{"/api/app-usage/summary?from=bad", 400},
		{"/api/app-usage/switches", 200},
		{"/api/app-usage/switches?from=2026-03-09&to=2026-03-10", 200},
		{"/api/app-usage/hourly?date=2026-03-10&by=app", 200},
		{"/api/app-usage/summary?from=2025-01-01&to=2026-03-10", 400},
		{"/api/app-usage/daily", 200},
		{"/api/app-usage/daily?from=2026-03-01&to=2026-03-10", 200},
		{"/api/app-usage/daily?from=2026-03-09", 200},
		{"/api/app-usage/daily?from=2026-03-10&to=2026-03-09", 400},
		{"/api/app-usage/hourly", 200},
		{"/api/app-usage/hourly?date=2026-03-10", 200},
		{"/api/app-usage/hourly?date=bad", 400},
		{"/api/app-timeline", 200},
		{"/api/app-timeline?date=2026-03-10", 200},
		{"/api/app-timeline?date=bad", 400},
		{"/api/app-sessions?app_key=code.exe&date=2026-03-10", 200},
		{"/api/app-sessions?date=2026-03-10", 400},
		{"/api/app-sessions?app_key=code.exe&limit=0", 400},
		{"/api/app-sessions?app_key=code.exe&limit=501", 400},
		{"/api/app-sessions?app_key=code.exe&limit=abc", 400},
	}
	for _, c := range cases {
		resp := server.Handle(Request{Method: "GET", Path: c.path})
		if resp.Status != c.status {
			t.Fatalf("GET %s -> status %d body %s, want %d", c.path, resp.Status, resp.Body, c.status)
		}
	}

	// /api/status keeps every legacy Snapshot field and adds a tracking health
	// object so the UI can show collection state without breaking old clients.
	status := server.Handle(Request{Method: "GET", Path: "/api/status"})
	if status.Status != 200 {
		t.Fatalf("status -> %d", status.Status)
	}
	var view map[string]any
	decodeBody(t, status.Body, &view)
	for _, field := range []string{"status", "paused", "locale", "app_tracking_enabled", "tracking"} {
		if _, ok := view[field]; !ok {
			t.Fatalf("/api/status missing %q: %v", field, view)
		}
	}
	tracking, _ := view["tracking"].(map[string]any)
	for _, field := range []string{"enabled", "running", "check_interval_seconds"} {
		if _, ok := tracking[field]; !ok {
			t.Fatalf("tracking missing %q: %v", field, tracking)
		}
	}

	// Empty store responses must be JSON arrays/objects, not null.
	var usage []map[string]any
	decodeBody(t, server.Handle(Request{Method: "GET", Path: "/api/app-usage?date=2026-03-10"}).Body, &usage)
	if usage == nil {
		t.Fatal("empty usage must be an empty array, not null")
	}
	var daily []map[string]any
	decodeBody(t, server.Handle(Request{Method: "GET", Path: "/api/app-usage/daily?from=2026-03-01&to=2026-03-03"}).Body, &daily)
	if len(daily) != 3 {
		t.Fatalf("daily range 03-01..03-03 = %d rows, want 3 (zero-filled)", len(daily))
	}
	var hourly []map[string]any
	decodeBody(t, server.Handle(Request{Method: "GET", Path: "/api/app-usage/hourly?date=2026-03-10"}).Body, &hourly)
	if len(hourly) != 24 {
		t.Fatalf("hourly rows = %d, want 24", len(hourly))
	}
}
