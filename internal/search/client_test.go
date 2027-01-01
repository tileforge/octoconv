package search

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/google/uuid"
)

func TestSearchClient(t *testing.T) {
	token := t.TempDir() + "/token"
	if err := os.WriteFile(token, []byte("secret\r\n"), 0600); err != nil {
		t.Fatal(err)
	}
	env := map[string]string{"SEARCH_TOKEN_FILE": token, "SEARCH_VECTOR_BACKEND": "pgvector"}
	get := func(key string) string { return env[key] }
	if c, err := New(get); err != nil || c != nil {
		t.Fatal("search enabled by default")
	}
	for key, values := range map[string][]string{
		"SEARCH_ENABLED":        {"on", "1"},
		"SEARCH_VECTOR_BACKEND": {"", "unknown"},
		"SEARCH_TOKEN_FILE":     {"", "missing"},
		"SEARCH_URL": {"", "https://user@search", "https://search:0", "https://search:65536", "https://search/?q=1",
			"https://search#fragment", "ftp://search", "http://192.0.2.12", "http://search:8080", "http://localhost.example",
			"http://10.10.0.1", "http://[fd00::1]", "http://[::ffff:192.168.0.1]", "http://0.0.0.0",
			"unix:relative", "unix://host/run/s.sock", "unix:///run/s.sock?bad", "unix:///run/s.sock#bad",
			"unix:///run/s%00.sock", "unix:///", "unix:///tmp/../s.sock"},
	} {
		for _, v := range values {
			env["SEARCH_URL"] = "https://search:8080"
			env["SEARCH_ENABLED"] = "true"
			orig := env[key]
			env[key] = v
			if _, err := New(get); err == nil {
				t.Errorf("accepted %s=%q", key, v)
			}
			env[key] = orig
		}
	}
	for _, endpoint := range []string{"https://search:8080", "http://localhost:8080", "http://[::1]", "http://127.0.0.2"} {
		env["SEARCH_URL"] = endpoint
		if c, err := New(get); err != nil || c.http.Transport.(*http.Transport).Proxy != nil {
			t.Fatalf("invalid transport for %s: %v", endpoint, err)
		}
	}
	owner := uuid.New()
	test := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" || r.Header.Get("Authorization") != "Bearer secret" {
			t.Error("invalid search authentication")
		}
		switch strings.TrimPrefix(r.URL.Path, "/v1/clients/"+owner.String()+"/") {
		case "claim":
			data, _ := io.ReadAll(r.Body)
			if !strings.Contains(string(data), `"files":[]`) {
				t.Error("missing empty snapshot")
			}
			_, _ = io.WriteString(w, `{"item":null}`)
		case "reset":
			http.Redirect(w, r, "/leak", 307)
		case "complete":
			w.WriteHeader(409)
		case "forget":
			w.WriteHeader(204)
		case "query":
			_, _ = io.WriteString(w, strings.Repeat(" ", maxBody)+`{}`)
		default:
			t.Error("unexpected path or redirect")
		}
	}))
	defer test.Close()
	env["SEARCH_URL"] = test.URL
	c, err := New(get)
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	if c.http.Transport.(*http.Transport).Proxy != nil || c.http.Timeout <= 0 {
		t.Fatal("unsafe transport")
	}
	if err := c.Reset(ctx, owner); err == nil {
		t.Fatal("redirect accepted")
	}
	if _, err := c.Claim(ctx, owner, nil, false); err == nil {
		t.Fatal("nil snapshot")
	}
	if _, err := c.Claim(ctx, owner, []File{}, false); err != nil {
		t.Fatal(err)
	}
	if err := c.Complete(ctx, owner, Completion{}); !errors.Is(err, ErrStale) {
		t.Fatal(err)
	}
	if err := c.Complete(ctx, owner, Completion{SHA256: strings.Repeat("x", maxBody)}); !errors.Is(err, errUnavailable) {
		t.Fatal(err)
	}
	if err := c.post(ctx, owner, "query", struct{}{}, &struct{}{}); err == nil {
		t.Fatal("oversized response")
	}
	stop, cancel := context.WithCancel(ctx)
	cancel()
	if err := c.Forget(stop, owner, Ref{}); err == nil {
		t.Fatal("cancellation ignored")
	}
}

func TestSearchUnixSocket(t *testing.T) {
	token := t.TempDir() + "/token"
	if err := os.WriteFile(token, []byte("secret"), 0600); err != nil {
		t.Fatal(err)
	}
	dir, err := os.MkdirTemp("", "socket")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	socket := dir + "/search.sock"
	env := map[string]string{"SEARCH_ENABLED": "true", "SEARCH_VECTOR_BACKEND": "pgvector",
		"SEARCH_TOKEN_FILE": token, "SEARCH_URL": "unix://" + socket}
	c, err := New(func(key string) string { return env[key] })
	if err != nil {
		t.Fatal(err)
	}
	owner := uuid.New()
	if err := c.Reset(t.Context(), owner); !errors.Is(err, errUnavailable) {
		t.Fatalf("missing socket: %v", err)
	}
	ln, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" || r.URL.Path != "/v1/clients/"+owner.String()+"/reset" || r.Header.Get("Authorization") != "Bearer secret" {
			t.Error("unexpected Search request")
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	server.Listener.Close()
	server.Listener = ln
	server.Start()
	defer server.Close()
	if c.http.Transport.(*http.Transport).Proxy != nil {
		t.Fatal("unix socket must bypass proxies")
	}
	if err := c.Reset(t.Context(), owner); err != nil {
		t.Fatal(err)
	}
}
