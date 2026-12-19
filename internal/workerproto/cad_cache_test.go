package workerproto

import (
	"encoding/hex"
	"encoding/json"
	"strings"
	"testing"

	"github.com/google/uuid"
)

func TestCADCacheExtensions(t *testing.T) {
	session, client, other := uuid.New(), uuid.New(), uuid.New()
	const capability = "octoconv.render.cad"
	scope := func(s, c uuid.UUID) string {
		ext := cadCacheExtensions(s, &c, capability, 3, "step", "png")
		key, _ := ext["cad_step_cache_scope"].(string)
		if _, err := hex.DecodeString(key); err != nil || len(key) != 64 || strings.Contains(key, c.String()) {
			t.Fatal("invalid scope")
		}
		return key
	}
	a := scope(session, client)
	if a != scope(session, client) || a == scope(session, other) || a == scope(uuid.New(), client) {
		t.Fatal("scope must be stable only within the same client and session")
	}
	for _, ext := range []map[string]any{
		cadCacheExtensions(session, nil, capability, 3, "step", "png"),
		cadCacheExtensions(session, &uuid.Nil, capability, 3, "step", "png"),
		cadCacheExtensions(uuid.Nil, &client, capability, 3, "step", "png"),
		cadCacheExtensions(session, &client, capability, 2, "step", "png"),
		cadCacheExtensions(session, &client, capability, 3, "iges", "png"),
		cadCacheExtensions(session, &client, capability, 3, "step", "stl"),
		cadCacheExtensions(session, &client, "octoconv.convert.cad", 3, "step", "png"),
	} {
		raw, err := json.Marshal(assignmentWire{Extensions: ext})
		if err != nil || ext != nil || strings.Contains(string(raw), "extensions") {
			t.Fatal("unexpected cache extension")
		}
	}
}
