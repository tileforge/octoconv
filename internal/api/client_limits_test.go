//go:build integration

package api

import (
	"encoding/json"
	"errors"
	"testing"

	"github.com/tileforge/octoconv/internal/convert"
	"github.com/tileforge/octoconv/internal/jobs"
)

func (a adminFixture) limits(t *testing.T, path string) clientLimitsView {
	t.Helper()
	rec := a.call(t, a.token, "GET", path, "", 200)
	var data clientLimitsView
	if err := json.Unmarshal(rec.Body.Bytes(), &data); err != nil {
		t.Fatal(err)
	}
	if len(data.Limits) != len(convert.AllEngines()) || data.Revision == "" {
		t.Fatal("incomplete engine list")
	}
	return data
}

func limitsBody(t *testing.T, view clientLimitsView) string {
	t.Helper()
	body, err := json.Marshal(map[string]any{"revision": view.Revision, "enforcement_mode": view.Mode, "limits": view.Limits})
	if err != nil {
		t.Fatal(err)
	}
	return string(body)
}

func TestClientLimitsAdmission(t *testing.T) {
	a := setupClientAdmin(t)
	first := a.issue(t, clientPath, "Factory")
	second := a.issue(t, clientPath, "Other factory")
	ctx := t.Context()
	path := clientPath + "/" + first.Client.String() + "/limits"
	view := a.limits(t, path)
	if view.Mode != "observe" || view.Disabled || view.ClientID != first.Client {
		t.Fatal("unexpected defaults")
	}
	zero := 0
	largest := "9223372036854775807"
	for i, row := range view.Limits {
		if row.Engine == convert.EngineImage {
			view.Limits[i].Concurrent = &zero
			view.Limits[i].DailyBytes = &largest
		}
	}
	a.call(t, a.token, "PUT", path, limitsBody(t, view), 204)
	if err := a.jobs.PreAdmit(ctx, first.Client, convert.EngineImage, 1); err != nil {
		t.Fatal(err)
	}
	view = a.limits(t, path)
	view.Mode = "enforce"
	a.call(t, a.token, "PUT", path, limitsBody(t, view), 204)
	if err := a.jobs.PreAdmit(ctx, first.Client, convert.EngineImage, 1); !errors.Is(err, jobs.ErrConcurrencyLimit) {
		t.Fatalf("expected rejection, got %v", err)
	}
	if err := a.jobs.PreAdmit(ctx, first.Client, convert.EngineArchive, 1); err != nil {
		t.Fatal(err)
	}
	if err := a.jobs.PreAdmit(ctx, second.Client, convert.EngineImage, 1); err != nil {
		t.Fatal(err)
	}
	row, err := a.repo.GetLimit(ctx, first.Client, convert.EngineImage)
	if err != nil || row == nil || row.MaxDailyBytes == nil || *row.MaxDailyBytes != 9223372036854775807 {
		t.Fatal("lost 64-bit precision")
	}
	view = a.limits(t, path)
	for i, row := range view.Limits {
		view.Limits[i] = engineLimit{Engine: row.Engine}
	}
	a.call(t, a.token, "PUT", path, limitsBody(t, view), 204)
	if err := a.jobs.PreAdmit(ctx, first.Client, convert.EngineImage, 1); err != nil {
		t.Fatal(err)
	}
	if rows, err := a.repo.ListLimits(ctx, first.Client); err != nil || len(rows) != 0 {
		t.Fatal("cleared limits left configured rows")
	}
}
