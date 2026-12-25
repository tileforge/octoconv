package diagnostics

import (
	"slices"

	"github.com/getsentry/sentry-go"
)

// UIError contains no message, URL, stack text or arbitrary metadata.
// Browser input is untrusted even for authenticated API clients.
type UIError struct {
	Kind, Name, View, Bundle string
	Line, Column             int
}

func (r *Reporter) UIEnabled() bool { return r != nil && r.ui }

// ReportUI accepts only known workspace labels and bounded code coordinates.
func (r *Reporter) ReportUI(u UIError) bool {
	if !r.UIEnabled() ||
		!slices.Contains([]string{"error", "unhandledrejection"}, u.Kind) ||
		!slices.Contains([]string{"Error", "TypeError", "RangeError", "ReferenceError", "SyntaxError", "URIError", "EvalError", "AggregateError"}, u.Name) ||
		!slices.Contains([]string{"jobs", "formats", "workers", "monitoring", "clients", "queue", "storage", "server", "notifications", "audit", "workflows", "users"}, u.View) ||
		!slices.Contains([]string{"index", "NotificationCenter", "QueuePanel", "ServerPanel", "StoragePanel", "AuditPanel", "ClientsPanel", "MonitoringPanel", "UsageChart", "WorkflowsPanel", "WorkflowProgress", "shared"}, u.Bundle) ||
		u.Line < 1 || u.Line > 10000000 || u.Column < 0 || u.Column > 10000000 {
		return false
	}
	frame := sentry.Frame{Filename: u.Bundle + ".js", Lineno: u.Line, Colno: u.Column, InApp: true}
	r.send(&sentry.Event{
		Level: sentry.LevelError, Platform: "javascript", Transaction: u.View,
		Tags:      map[string]string{"component": "ui", "view": u.View, "kind": u.Kind},
		Exception: []sentry.Exception{{Type: u.Name, Value: "Unhandled workspace error", Stacktrace: &sentry.Stacktrace{Frames: []sentry.Frame{frame}}}},
	})
	return true
}
