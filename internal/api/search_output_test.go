package api

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/google/uuid"
	"github.com/minio/minio-go/v7"
	"github.com/tileforge/octoconv/internal/jobs"
	"github.com/tileforge/octoconv/internal/search"
	"github.com/tileforge/octoconv/internal/storage"
	"github.com/tileforge/octoconv/internal/workerproto"
)

type failedFingerprintStore struct {
	ruleStore
	stream, exists bool
	probeErr       error
	probed         string
}

func (s *failedFingerprintStore) Download(_ context.Context, key string) (io.ReadCloser, error) {
	err := fmt.Errorf("stat %q: %w", key, minio.ErrorResponse{Code: "NoSuchKey"})
	if s.stream {
		return io.NopCloser(iotest.ErrReader(err)), nil
	}
	return nil, err
}

func (s *failedFingerprintStore) ObjectExists(_ context.Context, key string) (bool, error) {
	s.probed = key
	return s.exists, s.probeErr
}

func TestSearchFingerprintResult(t *testing.T) {
	good := []byte(`{"schema_version":1,"volume_mm3":12000.0,"area_mm2":6400.0,"solids":1,"moments_mm2":[50.0,100.0,120.0],"holes":[]}`)
	for _, tc := range []struct {
		name  string
		retry int
	}{
		{"ready", 0}, {"foreign", -1}, {"oversize", -1}, {"wrong operation", -1}, {"wrong key", -1}, {"wrong size", -1}, {"malformed", -1}, {"transient", 30},
		{"missing on open", -1}, {"missing on read", -1}, {"exists on probe", 30}, {"probe failure", 30},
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
			case "missing on open", "missing on read", "exists on probe", "probe failure":
				store := &failedFingerprintStore{ruleStore: f.store, stream: tc.name == "missing on read" || tc.name == "probe failure", exists: tc.name == "exists on probe"}
				if tc.name == "probe failure" {
					store.probeErr = errors.New("unavailable")
				}
				f.lib.Store = store
			}
			f.store.dataByKey[out.ObjectKey] = raw
			f.repo.getJob = job
			f.repo.outputs = []jobs.Output{out}
			result := search.Completion{JobID: &id}
			f.s.searchCAD(t.Context(), f.lib, "cad", &result)
			if store, ok := f.lib.Store.(*failedFingerprintStore); ok && store.probed != key {
				t.Errorf("probed %q, want %q", store.probed, key)
			}
			if result.RetrySeconds != tc.retry || (result.JobID != nil) != (tc.retry == 30) || (len(result.Fingerprint) > 0) != (tc.retry == 0) {
				t.Fatalf("unexpected result %+v", result)
			}
		})
	}
}
