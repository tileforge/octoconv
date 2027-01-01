package workerpreview

import (
	"context"
	"path/filepath"
	"testing"
	"time"
)

func TestOptional(t *testing.T) {
	if New(nil) != nil || New([]byte(`{"enabled":true,"format":"png","sizes":[128],"links":[]}`)) != nil {
		t.Fatal("invalid plan")
	}
	w := New([]byte(`{"enabled":true,"format":"png","sizes":[128],"links":["a"]}`))
	f := &fake{fail: true}
	in := filepath.Join(t.TempDir(), "in.ext")
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	w.Generate(ctx, in, f)
	if f.calls != 0 {
		t.Fatal("no time for primary upload")
	}
	w.Generate(t.Context(), in, f)
	if f.calls != 1 || w.Upload(t.Context(), nil) != nil {
		t.Fatal("failed render published")
	}
}
