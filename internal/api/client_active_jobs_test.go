//go:build integration

package api

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/tileforge/octoconv/internal/jobs"
)

func (a adminFixture) addWork(t *testing.T, client uuid.UUID, engine string) uuid.UUID {
	t.Helper()
	id, err := a.jobs.Create(t.Context(), jobs.CreateParams{ClientID: client, Operation: "convert", Engine: engine,
		SourceFormat: "png", TargetFormat: "jpg", CallbackURL: "https://private.invalid/callback", CorrelationID: "private-correlation",
		Opts: map[string]any{"secret": "private-option"}, Inputs: []jobs.Input{
			{ObjectKey: "private/one", Filename: "private.png", SizeBytes: 15}, {Ordinal: 1, ObjectKey: "private/two", Filename: "private.txt", SizeBytes: 10}}})
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func (a adminFixture) workPage(t *testing.T, path string) jobs.ActiveJobPage {
	t.Helper()
	rec := a.call(t, a.token, "GET", path, "", 200)
	var page jobs.ActiveJobPage
	if err := json.Unmarshal(rec.Body.Bytes(), &page); err != nil {
		t.Fatal(err)
	}
	for _, value := range []string{"private", "filename", "token", "object_key", "callback_url", "correlation_id", "options", "download_url", a.token} {
		if strings.Contains(rec.Body.String(), value) {
			t.Fatalf("private fields in list")
		}
	}
	if page.Jobs == nil || page.Engines == nil || page.SnapshotAt.IsZero() {
		t.Fatal("missing snapshot or collections")
	}
	return page
}

func TestClientActiveJobs(t *testing.T) {
	a := setupClientAdmin(t)
	ctx := t.Context()
	c := a.issue(t, clientPath, "Factory")
	other := a.issue(t, clientPath, "Other factory")
	path := clientPath + "/" + c.Client.String() + "/active-jobs"
	if page := a.workPage(t, path); page.ClientID != c.Client || len(page.Jobs) != 0 || len(page.Engines) != 0 || page.NextCursor != nil {
		t.Fatal("expected empty snapshot")
	}
	id := a.addWork(t, c.Client, "image")
	queued := a.addWork(t, c.Client, "cad")
	foreign := a.addWork(t, other.Client, "image")
	if err := a.jobs.MarkActive(ctx, id); err != nil {
		t.Fatal(err)
	}
	if err := a.jobs.UpdateProgress(ctx, id, 38, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := a.jobs.UpdateStage(ctx, id, "render", 3, 4); err != nil {
		t.Fatal(err)
	}
	pool := workerAdminPool(t)
	if _, err := pool.Exec(ctx, `UPDATE jobs SET admitted_input_bytes=9007199254740993 WHERE id=$1`, id); err != nil {
		t.Fatal(err)
	}
	page := a.workPage(t, path)
	if len(page.Engines) != 2 || page.Engines[0].Queued != 1 || page.Engines[1].Active != 1 || len(page.Jobs) != 2 {
		t.Fatalf("incorrect counts: %+v", page)
	}
	if page.Jobs[0].ID != id || page.Jobs[1].ID != queued || page.Jobs[1].BytesIn != "25" {
		t.Fatal("wrong jobs or order")
	}
	row := page.Jobs[0]
	if row.StartedAt == nil || row.ProgressPct == nil || *row.ProgressPct != 38 || row.Stage == nil || *row.Stage != "render" || row.BytesIn != "9007199254740993" {
		t.Fatalf("bad progress or size: %+v", row)
	}
	for _, query := range []string{"?status=active", "?engine=image", "?status=active&engine=image"} {
		filtered := a.workPage(t, path+query)
		if len(filtered.Engines) != 2 || len(filtered.Jobs) != 1 || filtered.Jobs[0].ID != id {
			t.Fatal("incorrect filter or unfiltered counters")
		}
	}
	if rows := a.workPage(t, path+"?engine=cad&status=active").Jobs; len(rows) != 0 {
		t.Fatal("filters not combined")
	}
	for _, job := range []uuid.UUID{id, queued, foreign} {
		a.call(t, a.token, "GET", "/v1/jobs/"+job.String(), "", 404)
		a.call(t, a.token, "POST", "/v1/jobs/"+job.String()+"/cancel", "", 404)
	}
	if err := a.jobs.Cancel(ctx, queued); err != nil {
		t.Fatal(err)
	}
	if err := a.jobs.AddOutput(ctx, id, jobs.Output{ObjectKey: "private/out", Filename: "private.jpg", Format: "jpg", SizeBytes: 22}); err != nil {
		t.Fatal(err)
	}
	if err := a.jobs.MarkDone(ctx, id, 0); err != nil {
		t.Fatal(err)
	}
	if page = a.workPage(t, path); len(page.Jobs) != 0 || len(page.Engines) != 0 {
		t.Fatal("terminal jobs remained in snapshot")
	}
}
