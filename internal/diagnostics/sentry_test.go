package diagnostics

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
)

func configure(t *testing.T, server string, options map[string]string) *Reporter {
	t.Helper()
	options["SENTRY_DSN"] = strings.Replace(server, "http://", "http://public@", 1) + "/sentry/23"
	r, err := New(func(key string) string { return options[key] })
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestSentryConfig(t *testing.T) {
	disabled, err := New(func(k string) string {
		if k == "SENTRY_DSN" {
			return ""
		}
		return "true"
	})
	if err != nil || disabled != nil || disabled.UIEnabled() {
		t.Fatal("DSN required")
	}
	disabled.Close()
	for _, v := range []string{"NaN", "-0.01", "+Inf", "1.1", "secret"} {
		_, err := New(func(k string) string {
			return map[string]string{"SENTRY_DSN": "https://public@host.invalid/123", "SENTRY_TRACES_SAMPLE_RATE": v}[k]
		})
		if err == nil || strings.Contains(err.Error(), "secret") {
			t.Fatal("unsafe sampling configuration")
		}
	}
	for _, s := range []string{"http://secret@host.invalid/1", "https://secret@/1", "https://user:secret@host.invalid/1", "https://secret@host.invalid", "https://public@host.invalid/1?token=secret", "secret"} {
		_, err := New(func(k string) string {
			if k == "SENTRY_DSN" {
				return s
			}
			return ""
		})
		if err == nil || strings.Contains(err.Error(), "secret") {
			t.Fatal("unsafe DSN handling")
		}
	}
}

func TestSentryEnvelopes(t *testing.T) {
	events := make(chan string, 20)
	sink := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.URL.Path != "/sentry/api/23/envelope/" || req.Method != "POST" || !strings.Contains(req.Header.Get("X-Sentry-Auth"), "sentry_key=public") {
			t.Error("unexpected envelope request")
		}
		raw, err := io.ReadAll(req.Body)
		if err != nil {
			t.Error(err)
		}
		events <- string(raw)
	}))
	defer sink.Close()
	r := configure(t, sink.URL, map[string]string{"SENTRY_ENVIRONMENT": "test", "SENTRY_RELEASE": "core@1.2.3", "SENTRY_TRACES_SAMPLE_RATE": "1", "SENTRY_UI_ENABLED": "true"})
	router := chi.NewRouter()
	router.Use(middleware.Recoverer)
	router.Use(r.Middleware)
	router.Get("/healthz", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(503) })
	router.Route("/v1", func(sub chi.Router) {
		sub.Get("/jobs/{id}", func(w http.ResponseWriter, req *http.Request) {
			switch req.Header.Get("Case") {
			case "failed":
				http.Error(w, "secret-body", 500)
			case "panic":
				panic("secret-panic")
			case "paused":
				w.Header().Set("Retry-After", "60")
				w.WriteHeader(503)
			case "error":
				w.WriteHeader(401)
			default:
				if err := http.NewResponseController(w).Flush(); err != nil {
					t.Error(err)
				}
			}
		})
		sub.Post("/diagnostics/ui", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(204) })
	})
	for test, want := range map[string]int{"failed": 500, "panic": 500, "paused": 503, "error": 401, "ok": 200} {
		req := httptest.NewRequest("GET", "https://secret-host/v1/jobs/secret-file.stl?sig=secret-query", strings.NewReader("secret-body"))
		req.Header.Set("Case", test)
		req.Header.Set("Authorization", "ApiKey secret-key")
		req.Header.Set("Cookie", "session=secret-cookie")
		req.Header.Set("X-Request-Id", "secret-request")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != want {
			t.Errorf("%s status %d", test, rec.Code)
		}
	}
	router.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/healthz", nil))
	router.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("POST", "/v1/diagnostics/ui", nil))
	if !r.ReportUI(UIError{"unhandledrejection", "ReferenceError", "jobs", "index", 35, 50}) {
		t.Fatal("UI event rejected")
	}
	for i := range 4 {
		u := UIError{"error", "Error", "jobs", "index", 1, 0}
		*([]*string{&u.Kind, &u.Name, &u.View, &u.Bundle}[i]) = "secret"
		if r.ReportUI(u) {
			t.Fatal("free text accepted")
		}
	}
	r.Close()
	if len(events) != 4 {
		t.Fatalf("event count %d", len(events))
	}
	seen := map[string]bool{}
	for range 4 {
		envelope := <-events
		for index, forbidden := range []string{"secret", `"server_name"`, `"abs_path"`, `"request":`, `"breadcrumbs":`, `"vars":`, `"context_line":`, `"modules":`} {
			if forbidden != "" && strings.Contains(envelope, forbidden) {
				t.Fatalf("private data in envelope, rule %d", index)
			}
		}
		lines := strings.Split(strings.TrimSpace(envelope), "\n")
		if len(lines) != 3 {
			t.Fatal("unexpected envelope layout")
		}
		var e struct {
			Environment, Release, Platform, Transaction, Type string
			Tags                                              map[string]string
			User                                              map[string]any
		}
		if err := json.Unmarshal([]byte(lines[2]), &e); err != nil {
			t.Fatal(err)
		}
		if len(e.User) > 0 {
			t.Fatal("unexpected user data")
		}
		if e.Environment != "test" || e.Release != "core@1.2.3" {
			t.Fatal("missing labels")
		}
		if e.Tags["component"] == "core" && e.Transaction != "GET /v1/jobs/{id}" {
			t.Fatal("missing route template")
		}
		switch {
		case e.Type == "transaction":
			if !strings.Contains(lines[1], `"transaction"`) || !strings.Contains(envelope, "trace_id") || !strings.Contains(envelope, "start_timestamp") {
				t.Fatal("bad trace")
			}
			seen["trace"] = true
		case strings.Contains(envelope, "Panic"):
			if !strings.Contains(envelope, "sentry_test.go") {
				t.Fatal("missing code frame")
			}
			seen["panic"] = true
		case strings.Contains(envelope, "HTTP 500"):
			seen["http"] = true
		case e.Platform == "javascript" && e.Tags["component"] == "ui" && strings.Contains(envelope, "ReferenceError"):
			seen["ui"] = true
		}
	}
	if len(seen) != 4 {
		t.Fatalf("missing event, got %v", seen)
	}
}

func TestSentryDoesNotBlockOrFollowRedirects(t *testing.T) {
	entered := make(chan struct{}, 2)
	release := make(chan struct{})
	sink := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.URL.Path == "/redirect" {
			t.Error("followed redirect")
			return
		}
		entered <- struct{}{}
		<-release
		http.Redirect(w, req, "/redirect", http.StatusTemporaryRedirect)
	}))
	defer sink.Close()
	r := configure(t, sink.URL, map[string]string{})
	router := chi.NewRouter()
	router.Use(r.Middleware)
	router.Get("/", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(502) })
	done := make(chan struct{})
	go func() {
		defer close(done)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest("GET", "/", nil))
		if rec.Code != 502 {
			t.Error("overrode response")
		}
	}()
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Error("no delivery")
	}
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Error("blocked on collector")
	}
	close(release)
	r.Close()
}
