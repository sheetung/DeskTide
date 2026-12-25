// Package web contains the control-center frontend and its desktop RPC API.
// The UI is embedded in the Tauri executable; no HTTP listener is created.
package web

import (
	"encoding/json"
	"fmt"
	"net/url"
	"path"
	"strconv"
	"strings"
	"time"

	"desktide/internal/app"
	"desktide/internal/config"
	"desktide/internal/stats"
)

type Request struct {
	Method string          `json:"method"`
	Path   string          `json:"path"`
	Body   json.RawMessage `json:"body,omitempty"`
}

type Response struct {
	Status int             `json:"status"`
	Body   json.RawMessage `json:"body"`
}

type Server struct {
	app *app.App
}

type actionRequest struct {
	Action string `json:"action"`
}

type localeRequest struct {
	Locale string `json:"locale"`
}

func NewServer(application *app.App) *Server {
	return &Server{app: application}
}

// Handle is the desktop transport's boundary. It accepts only the routes used
// by the embedded page; tray and notification actions use the same action API.
func (s *Server) Handle(request Request) Response {
	parsed, err := url.ParseRequestURI(request.Path)
	if err != nil {
		return errorResponse(400, "invalid request path")
	}
	method := strings.ToUpper(request.Method)
	if method == "" {
		method = "GET"
	}
	writer := &responseWriter{}
	body := request.Body
	if len(body) == 0 {
		body = json.RawMessage("null")
	}

	switch {
	case parsed.Path == "/api/status" && method == "GET":
		writer.writeJSON(200, s.statusView())
	case strings.HasPrefix(parsed.Path, "/locales/") && method == "GET":
		s.handleLocale(writer, parsed.Path)
	case parsed.Path == "/api/locale" && method == "POST":
		s.handleLocalePreference(writer, body)
	case parsed.Path == "/api/stats" && method == "GET":
		s.handleStats(writer, parsed.Query().Get("range"))
	case parsed.Path == "/api/app-usage" && method == "GET":
		r, ok := parseRangeQuery(writer, s, parsed)
		if !ok {
			return writer.response()
		}
		usage, err := s.app.AppUsageRange(r)
		if err != nil {
			return errorResponse(500, err.Error())
		}
		if usage == nil {
			usage = []stats.AppUsageRow{}
		}
		writer.writeJSON(200, usage)
	case parsed.Path == "/api/app-usage/summary" && method == "GET":
		r, ok := parseRangeQuery(writer, s, parsed)
		if !ok {
			return writer.response()
		}
		sum, err := s.app.AppUsageSummary(r)
		if err != nil {
			return errorResponse(500, err.Error())
		}
		writer.writeJSON(200, sum)
	case parsed.Path == "/api/app-usage/switches" && method == "GET":
		r, ok := parseRangeQuery(writer, s, parsed)
		if !ok {
			return writer.response()
		}
		switches, err := s.app.AppSwitchStats(r)
		if err != nil {
			return errorResponse(500, err.Error())
		}
		writer.writeJSON(200, switches)
	case parsed.Path == "/api/app-usage/daily" && method == "GET":
		// Default (no params): trailing seven days ending today. A range or a
		// single date always yields exactly the requested inclusive days.
		r, err := s.app.ParseStatsRange(parsed.Query().Get("from"), parsed.Query().Get("to"))
		if err != nil {
			return errorResponse(400, err.Error())
		}
		if parsed.Query().Get("from") == "" && parsed.Query().Get("to") == "" {
			end, perr := time.Parse("2006-01-02", r.To)
			if perr != nil {
				return errorResponse(400, perr.Error())
			}
			r.From = end.AddDate(0, 0, -6).Format("2006-01-02")
		}
		series, err := s.app.AppDailySeries(r)
		if err != nil {
			return errorResponse(500, err.Error())
		}
		if series == nil {
			series = []stats.DayUsage{}
		}
		writer.writeJSON(200, series)
	case parsed.Path == "/api/app-usage/hourly" && method == "GET":
		day := parsed.Query().Get("date")
		if day == "" {
			day = parsed.Query().Get("from")
		}
		if day == "" {
			r, err := s.app.ParseStatsRange("", "")
			if err != nil {
				return errorResponse(400, err.Error())
			}
			day = r.From
		} else if err := stats.ValidateStatsRange(day, day); err != nil {
			return errorResponse(400, err.Error())
		}
		if parsed.Query().Get("by") == "app" {
			rows, herr := s.app.AppHourlyByApp(day)
			if herr != nil {
				return errorResponse(500, herr.Error())
			}
			if rows == nil {
				rows = []stats.HourAppUsage{}
			}
			writer.writeJSON(200, rows)
			break
		}
		hours, err := s.app.AppHourlyBreakdown(day)
		if err != nil {
			return errorResponse(500, err.Error())
		}
		writer.writeJSON(200, hours)
	case parsed.Path == "/api/app-sessions" && method == "GET":
		appKey := parsed.Query().Get("app_key")
		if appKey == "" {
			return errorResponse(400, "app_key is required")
		}
		r, ok := parseRangeQuery(writer, s, parsed)
		if !ok {
			return writer.response()
		}
		limit := 50
		if raw := parsed.Query().Get("limit"); raw != "" {
			n, convErr := strconv.Atoi(raw)
			if convErr != nil || n <= 0 || n > 500 {
				return errorResponse(400, "limit must be between 1 and 500")
			}
			limit = n
		}
		sessions, err := s.app.AppSessions(appKey, r, limit)
		if err != nil {
			return errorResponse(500, err.Error())
		}
		if sessions == nil {
			sessions = []stats.AppSessionRow{}
		}
		writer.writeJSON(200, sessions)
	case parsed.Path == "/api/app-timeline" && method == "GET":
		// Legacy no-arg call keeps returning today's timeline; an explicit date
		// generalizes it for the range/detail views.
		var timeline []stats.TimelineEntry
		var err error
		if day := parsed.Query().Get("date"); day != "" {
			if derr := stats.ValidateStatsRange(day, day); derr != nil {
				return errorResponse(400, derr.Error())
			}
			timeline, err = s.app.AppTimelineFor(day)
		} else {
			timeline, err = s.app.AppTimeline()
		}
		if err != nil {
			return errorResponse(500, err.Error())
		}
		if timeline == nil {
			timeline = []stats.TimelineEntry{}
		}
		writer.writeJSON(200, timeline)
	case parsed.Path == "/api/config" && method == "POST":
		s.handleConfig(writer, body)
	case parsed.Path == "/api/test-notification" && method == "POST":
		if err := s.app.TestNotification(); err != nil {
			return errorResponse(500, err.Error())
		}
		writer.writeJSON(200, map[string]string{"message": "notification sent"})
	case parsed.Path == "/api/action" && method == "POST":
		var action actionRequest
		if !decodeJSON(body, &action, writer) {
			break
		}
		s.handleAction(writer, action.Action)
	default:
		return errorResponse(404, "not found")
	}
	return writer.response()
}

// parseRangeQuery resolves from/to (or a single date) for an endpoint; an
// invalid range or date gets a 400 body and ok=false.
func parseRangeQuery(w *responseWriter, s *Server, parsed *url.URL) (stats.StatsRange, bool) {
	q := parsed.Query()
	from, to := q.Get("from"), q.Get("to")
	if from == "" && to == "" {
		if date := q.Get("date"); date != "" {
			from, to = date, date
		}
	}
	r, err := s.app.ParseStatsRange(from, to)
	if err != nil {
		w.writeJSON(400, map[string]string{"error": err.Error()})
		return stats.StatsRange{}, false
	}
	return r, true
}

// statusView is /api/status: the existing Snapshot fields (kept byte-for-byte
// compatible for the tray/frontend) plus background collection health so the
// UI can tell "tracking paused" apart from "collector broken".
func (s *Server) statusView() map[string]any {
	snap := s.app.Snapshot()
	view := map[string]any{
		"version":                        snap.Version,
		"has_update":                     snap.HasUpdate,
		"latest_version":                 snap.LatestVersion,
		"release_url":                    snap.ReleaseURL,
		"status":                         snap.Status,
		"idle_seconds":                   snap.IdleSeconds,
		"idle_accumulated_seconds":       snap.IdleAccumulatedSeconds,
		"accumulated_seconds":            snap.AccumulatedSeconds,
		"remaining_seconds":              snap.RemainingSeconds,
		"remind_after_minutes":           snap.RemindAfterMinutes,
		"idle_reset_minutes":             snap.IdleResetMinutes,
		"check_interval_seconds":         snap.CheckIntervalSeconds,
		"detection_mode":                 snap.DetectionMode,
		"idle_threshold_seconds":         snap.IdleThresholdSeconds,
		"media_compensation":             snap.MediaCompensation,
		"media_compensation_cap_minutes": snap.MediaCompensationCapMinutes,
		"app_tracking_enabled":           snap.AppTrackingEnabled,
		"audio_detection_enabled":        snap.AudioDetectionEnabled,
		"excluded_apps":                  snap.ExcludedApps,
		"data_retention_days":            snap.DataRetentionDays,
		"record_window_titles":           snap.RecordWindowTitles,
		"notification_title":             snap.NotificationTitle,
		"notification_message":           snap.NotificationMessage,
		"theme":                          snap.Theme,
		"notification_error":             snap.NotificationError,
		"locale":                         snap.Locale,
		"paused":                         snap.Paused,
		"on_break":                       snap.OnBreak,
		"break_ends_at":                  snap.BreakEndsAt,
		"updated_at":                     snap.UpdatedAt,
		"tracking":                       s.app.TrackingHealth(),
	}
	return view
}

func (s *Server) handleLocale(w *responseWriter, requestPath string) {
	name := path.Base(requestPath)
	if name != "zh.json" && name != "en.json" {
		w.writeJSON(404, map[string]string{"error": "not found"})
		return
	}
	data, err := locales.ReadFile("locales/" + name)
	if err != nil {
		w.writeJSON(500, map[string]string{"error": "failed to load locale"})
		return
	}
	// Write the locale object verbatim. Marshaling the []byte would encode it
	// as a Base64 string and the page would receive no translation keys.
	if !json.Valid(data) {
		w.writeJSON(500, map[string]string{"error": "invalid locale file"})
		return
	}
	w.status = 200
	w.body = json.RawMessage(data)
}

func (s *Server) handleLocalePreference(w *responseWriter, body json.RawMessage) {
	var req localeRequest
	if !decodeJSON(body, &req, w) {
		return
	}
	if err := s.app.SetLocale(req.Locale); err != nil {
		w.writeJSON(500, map[string]string{"error": err.Error()})
		return
	}
	w.writeJSON(200, map[string]string{"locale": s.app.Locale()})
}

func (s *Server) handleStats(w *responseWriter, rangeKey string) {
	summary, err := s.app.Stats(rangeKey)
	if err != nil {
		w.writeJSON(500, map[string]string{"error": err.Error()})
		return
	}
	w.writeJSON(200, summary)
}

func (s *Server) handleConfig(w *responseWriter, body json.RawMessage) {
	var cfg config.Config
	if !decodeJSON(body, &cfg, w) {
		return
	}
	if err := s.app.UpdateConfig(cfg); err != nil {
		w.writeJSON(400, map[string]string{"error": err.Error()})
		return
	}
	w.writeJSON(200, map[string]string{"message": "saved"})
}

func (s *Server) handleAction(w *responseWriter, action string) {
	switch action {
	case "pause":
		w.writeJSON(200, s.app.Pause())
	case "resume":
		w.writeJSON(200, s.app.Resume())
	case "break":
		w.writeJSON(200, s.app.StartBreak())
	case "snooze":
		w.writeJSON(200, s.app.Snooze())
	default:
		w.writeJSON(400, map[string]string{"error": "unknown action"})
	}
}

func decodeJSON(data json.RawMessage, target any, w *responseWriter) bool {
	if err := json.Unmarshal(data, target); err != nil {
		w.writeJSON(400, map[string]string{"error": "invalid json"})
		return false
	}
	return true
}

func errorResponse(status int, message string) Response {
	w := &responseWriter{}
	w.writeJSON(status, map[string]string{"error": message})
	return w.response()
}

type responseWriter struct {
	status int
	body   json.RawMessage
}

func (w *responseWriter) writeJSON(status int, value any) {
	data, err := json.Marshal(value)
	if err != nil {
		w.status = 500
		w.body, _ = json.Marshal(map[string]string{"error": fmt.Sprintf("json encode failed: %v", err)})
		return
	}
	w.status = status
	w.body = data
}

func (w *responseWriter) response() Response {
	if w.status == 0 {
		w.status = 200
	}
	if len(w.body) == 0 {
		w.body = json.RawMessage("null")
	}
	return Response{Status: w.status, Body: w.body}
}
