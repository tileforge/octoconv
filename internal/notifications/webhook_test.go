package notifications

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tileforge/octoconv/internal/webhook"
)

func TestWebhookConfig(t *testing.T) {
	const valid = "https://receiver.internal:8443/hook"
	key := strings.Repeat("x", 32)
	file := filepath.Join(t.TempDir(), "secret")
	if err := os.WriteFile(file, []byte(key+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	large := filepath.Join(t.TempDir(), "large")
	if err := os.WriteFile(large, []byte(strings.Repeat("x", 4100)), 0600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		url, secret, path string
		ok                bool
	}{
		{valid, key, "", true}, {valid, "", file, true}, {valid, "", large, false}, {valid, "", t.TempDir(), false},
		{"", key, "", false}, {valid, "", "", false}, {valid, key, file, false},
		{valid, "", file + ".missing", false}, {valid, "short", "", false}, {valid, key + "\n", "", false},
		{"http://private.internal", key, "", false},
		{"https://user:private@receiver.internal", key, "", false},
		{valid + "?token=private", key, "", false}, {valid + "#private", key, "", false},
		{"https://:443/private", key, "", false}, {"https://receiver.internal:99999/", key, "", false},
	} {
		env := map[string]string{"NOTIFICATION_WEBHOOK_URL": tc.url, "NOTIFICATION_WEBHOOK_SECRET": tc.secret, "NOTIFICATION_WEBHOOK_SECRET_FILE": tc.path}
		hook, err := NewWebhook(func(k string) string { return env[k] }, webhook.NewDeliverer())
		if (err == nil) != tc.ok {
			t.Errorf("expected valid=%t, got %v", tc.ok, err)
		}
		if err != nil && (strings.Contains(err.Error(), "private") || strings.Contains(err.Error(), key) || strings.Contains(err.Error(), file)) {
			t.Fatal("configuration error leaked host data")
		}
		if tc.ok && (hook == nil || string(hook.secret) != key) {
			t.Fatal("missing key")
		}
	}
	hook, err := NewWebhook(func(string) string { return "" }, nil)
	if err != nil || hook != nil {
		t.Fatal("must be disabled by default")
	}
}
