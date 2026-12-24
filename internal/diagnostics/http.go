package diagnostics

import (
	"math/rand/v2"
	"net/http"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/getsentry/sentry-go"
	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
)

// Middleware runs inside chi's Recoverer and Logger. Keep the original
// writer (including streaming support) and the original panic semantics.
func (r *Reporter) Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		start := time.Now()
		ww, ok := w.(middleware.WrapResponseWriter)
		if !ok {
			ww = middleware.NewWrapResponseWriter(w, req.ProtoMajor)
		}
		defer func() {
			failure := recover()
			if failure != nil {
				defer func() { panic(failure) }()
				if failure == http.ErrAbortHandler {
					return
				}
			}
			route := chi.RouteContext(req.Context()).RoutePattern()
			if route == "/healthz" || route == "/v1/diagnostics/ui" {
				return
			}
			status := ww.Status()
			if failure != nil {
				status = http.StatusInternalServerError
			}
			if status == 0 {
				status = http.StatusOK
			}
			failed := status >= 500 && status < 600 && !(status == 503 && ww.Header().Get("Retry-After") != "")
			trace := r.rate > 0 && rand.Float64() < r.rate && status < 400
			if !failed && !trace {
				return
			}
			// Use only static router templates. Drop arbitrary methods, unmatched
			// URLs, path arguments, query, headers, client identity and payloads.
			if route == "" {
				route = "unknown"
			}
			method := req.Method
			switch method {
			case "GET", "POST", "PUT", "DELETE", "PATCH", "HEAD", "OPTIONS":
			default:
				method = "OTHER"
			}
			name := method + " " + route
			e := &sentry.Event{Platform: "go", Transaction: name, Tags: map[string]string{"component": "core", "http.status_code": strconv.Itoa(status)}}
			if failed {
				ex := sentry.Exception{Type: "HTTP " + strconv.Itoa(status), Value: http.StatusText(status)}
				if failure != nil {
					ex.Type = "Panic"
					ex.Value = "Unhandled request panic"
					ex.Stacktrace = panicStack()
				}
				e.Level = sentry.LevelError
				e.Exception = []sentry.Exception{ex}
				e.Fingerprint = []string{"core", name, ex.Type}
			} else {
				e.Type = "transaction"
				e.StartTime = start
				e.Contexts = map[string]sentry.Context{"trace": {"trace_id": randomID(16), "span_id": randomID(8), "op": "http.server", "status": "ok"}}
			}
			r.send(e)
		}()
		next.ServeHTTP(ww, req)
	})
}

// Extract compiled code locations only. Never stringify the panic value.
func panicStack() *sentry.Stacktrace {
	var pcs [48]uintptr
	n := runtime.Callers(3, pcs[:])
	it := runtime.CallersFrames(pcs[:n])
	var frames []sentry.Frame
	for {
		f, more := it.Next()
		if strings.HasPrefix(f.Function, "github.com/tileforge/octoconv/") || strings.HasPrefix(f.Function, "main.") {
			frames = append(frames, sentry.Frame{Function: f.Function, Filename: filepath.Base(f.File), Lineno: f.Line, InApp: true})
		}
		if !more {
			break
		}
	}
	slices.Reverse(frames)
	return &sentry.Stacktrace{Frames: frames}
}
