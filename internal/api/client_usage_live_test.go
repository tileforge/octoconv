//go:build integration

package api

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/tileforge/octoconv/internal/jobs"
)

func TestClientUsageLive(t *testing.T) {
	a := setupClientAdmin(t)
	c := a.issue(t, clientPath, "Factory")
	other := a.issue(t, clientPath, "Another")
	path := clientPath + "/" + c.Client.String() + "/usage"
	ctx := t.Context()
	create := func(client uuid.UUID) uuid.UUID {
		t.Helper()
		id, err := a.jobs.Create(ctx, jobs.CreateParams{ClientID: client, Operation: "archive", Engine: "archive", TargetFormat: "zip",
			Inputs: []jobs.Input{{ObjectKey: "private/a", Filename: "a.txt", SizeBytes: 10}, {Ordinal: 1, ObjectKey: "private/b", Filename: "b.txt", SizeBytes: 20}}})
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	queued := create(c.Client)
	active := create(c.Client)
	create(other.Client)
	if err := a.jobs.MarkActive(ctx, active); err != nil {
		t.Fatal(err)
	}
	pool := workerAdminPool(t)
	if _, err := pool.Exec(ctx, `UPDATE jobs SET admitted_input_bytes=50,created_at=now()-interval '31 days' WHERE id=$1`, queued); err != nil {
		t.Fatal(err)
	}
	read := func() jobs.ClientUsage {
		t.Helper()
		rec := a.call(t, a.token, "GET", path+"?period=today", "", 200)
		var report jobs.ClientUsage
		if err := json.Unmarshal(rec.Body.Bytes(), &report); err != nil {
			t.Fatal(err)
		}
		for _, value := range []string{"private/", "a.txt", queued.String(), active.String(), c.Secret} {
			if strings.Contains(rec.Body.String(), value) {
				t.Fatal("job details disclosed")
			}
		}
		return report
	}
	report := read()
	if len(report.Daily) != 0 || len(report.Live) != 1 {
		t.Fatalf("wrong totals: %+v", report)
	}
	live := report.Live[0]
	if live.Engine != "archive" || live.Queued != 1 || live.Active != 1 || live.BytesIn != "80" {
		t.Fatalf("wrong live usage: %+v", live)
	}
	if err := a.jobs.Cancel(ctx, queued); err != nil {
		t.Fatal(err)
	}
	report = read()
	if len(report.Daily) != 1 || report.Daily[0].Canceled != 1 || report.Daily[0].BytesIn != "50" || len(report.Live) != 1 || report.Live[0].BytesIn != "30" || report.Live[0].Queued != 0 {
		t.Fatalf("job did not move to the ledger: %+v", report)
	}
}
