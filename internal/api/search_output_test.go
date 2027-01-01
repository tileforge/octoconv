package api

import (
	"bytes"
	"errors"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/tileforge/octoconv/internal/jobs"
	"github.com/tileforge/octoconv/internal/search"
	"github.com/tileforge/octoconv/internal/storage"
	"github.com/tileforge/octoconv/internal/workerproto"
)

func TestSearchFingerprintResult(t *testing.T) {
	good := []byte(`{"schema_version":1,"volume_mm3":12000.0,"area_mm2":6400.0,"solids":1,"moments_mm2":[50.0,100.0,120.0],"holes":[]}`)
	for _, tc := range []struct {
		name  string
		retry int
	}{
		{"ready", 0}, {"foreign", -1}, {"oversize", -1}, {"wrong operation", -1}, {"wrong key", -1}, {"wrong size", -1}, {"malformed", -1}, {"transient", 30},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newSearchFixture()
			id := uuid.New()
			job := &jobs.Job{ID: id, ClientID: f.lib.Client, Status: jobs.StatusDone, Operation: "fingerprint", Engine: "cad", SourceFormat: "step", TargetFormat: "json"}
			raw := good
			key := storage.AcceptedOutputKey(id, uuid.New(), 0, strings.Repeat("a", 64))
			out := jobs.Output{ObjectKey: key, Role: jobs.OutputRolePrimary, Format: "json", SizeBytes: int64(len(raw))}
			switch tc.name {
			case "foreign":
				job.ClientID = uuid.New()
			case "oversize":
				raw = append(bytes.Repeat([]byte(" "), workerproto.MaxFingerprintOutput), good...)
			case "wrong operation":
				job.Operation = "convert"
			case "wrong key":
				out.ObjectKey = "uploads/private"
			case "wrong size":
				out.SizeBytes++
			case "malformed":
				raw = []byte(`{"schema_version":1}`)
				out.SizeBytes = int64(len(raw))
			case "transient":
				f.repo.getErr = errors.New("unavailable")
			}
			f.store.dataByKey[out.ObjectKey] = raw
			f.repo.getJob = job
			f.repo.outputs = []jobs.Output{out}
			result := search.Completion{JobID: &id}
			f.s.searchCAD(t.Context(), f.lib, "cad", &result)
			if result.RetrySeconds != tc.retry || (result.JobID != nil) != (tc.retry == 30) || (len(result.Fingerprint) > 0) != (tc.retry == 0) {
				t.Fatalf("unexpected result %+v", result)
			}
		})
	}
}
