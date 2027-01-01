package search

import (
	"context"
	"errors"
	"io"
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
		"SEARCH_URL":            {"", "http://user@search", "http://search:0", "http://search:65536", "http://search/?q=1", "http://search#fragment", "ftp://search", "http://192.0.2.12"},
	} {
		for _, v := range values {
			env["SEARCH_URL"] = "http://search:8080"
			env["SEARCH_ENABLED"] = "true"
			orig := env[key]
			env[key] = v
			if _, err := New(get); err == nil {
				t.Errorf("accepted %s=%q", key, v)
			}
			env[key] = orig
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
