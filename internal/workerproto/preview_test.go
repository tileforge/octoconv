package workerproto

import (
	"strings"
	"testing"

	"github.com/google/uuid"
)

const imagePreview = `{"capabilities":[{"id":"octoconv.render.image","version":1,"client_operation":"render",
"legacy":{"operation":"render","engine":"image"},"inputs":[{"role":"source","min":1,"max":1}],
"outputs":[{"role":"primary","min":1,"max":1}],"parameter_schema":{},"formats":[{"from":"jpg","to":"png"}]}]}`

func TestPreviewManifest(t *testing.T) {
	for _, tc := range [][2]string{
		{`"parameter_schema":{}`, `"parameter_schema":{"type":"object","required":["language"]}`},
		{"jpg", "pdf"}, {"png", "webp"}, {"primary", "report"}, {"image", "ocr"}, {"octoconv.render.image", "octoconv.convert.image"}, {`"version":1`, `"version":2`}, {`"max":1`, `"max":2`}, {`"client_operation":"render"`, `"client_operation":"convert"`}} {
		if _, err := parseManifest([]byte(strings.ReplaceAll(imagePreview, tc[0], tc[1]))); err == nil {
			t.Errorf("accepted %v", tc)
		}
	}
}

func TestPreviewCatalog(t *testing.T) {
	pool := testPool(t)
	resetWorkerState(t, pool)
	t.Cleanup(func() { resetWorkerState(t, pool) })
	repo := NewRepo(pool)
	ctx, id := t.Context(), uuid.New()
	if err := repo.ApproveInitial(ctx, id, []byte(imagePreview)); err != nil {
		t.Fatal(err)
	}
	for _, step := range []struct {
		change string
		want   bool
	}{
		{"", true}, {"operator_paused=true", false}, {"operator_paused=false", true}, {"dispatch_enabled=false", false}, {"dispatch_enabled=true, revoked_at=now()", false},
	} {
		if step.change != "" {
			if _, err := pool.Exec(ctx, "UPDATE worker_identities SET "+step.change+" WHERE worker_id=$1", id); err != nil {
				t.Fatal(err)
			}
		}
		pairs, err := repo.PreviewFormats(ctx)
		if err != nil {
			t.Fatal(err)
		}
		m, found, err := repo.Lookup(ctx, "render", "jpeg", "png")
		if err != nil || found != step.want || found != m.MatchesPreview("image") || (len(pairs["image"]) == 1) != step.want {
			t.Fatalf("after %s: %v %v %v", step.change, pairs, m, err)
		}
	}
}
