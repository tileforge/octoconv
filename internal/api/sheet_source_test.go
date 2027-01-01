package api

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"
	"github.com/tileforge/octoconv/internal/accounts"
	"github.com/tileforge/octoconv/internal/jobs"
	"github.com/tileforge/octoconv/internal/storage"
)

func TestSheetSource(t *testing.T) {
	testStoredDocuments(t, "X-Octoconv-Sheet-Source", maxSheetSourceBytes, "csv", "xlsx")
}

func TestEPUBSource(t *testing.T) {
	testStoredDocuments(t, "X-Octoconv-EPUB-Source", maxViewSourceBytes, "epub")
}

func testStoredDocuments(t *testing.T, header string, limit int64, formats ...string) {
	t.Helper()
	for _, format := range formats {
		t.Run(format, func(t *testing.T) {
			id := uuid.New()
			data := []byte("id,name\n1,Деталь")
			in := jobs.Input{Filename: "table." + format, Format: format, SizeBytes: int64(len(data))}
			in.ObjectKey = storage.InputKey(id, 0, in.Filename)
			job := &jobs.Job{ID: id, SourceFormat: format, Status: jobs.StatusDone}
			repo := &repeatRepoFake{fakeRepo: fakeRepo{getJob: job}, inputs: []jobs.Input{in}}
			store := &mediaStoreFake{}
			store.available = true
			store.dataByKey = map[string][]byte{in.ObjectKey: data}
			srv, resolver := newTestServer(repo, store, &fakeQueue{})
			job.ClientID = resolver.client.ID
			router := srv.Routes()
			get := func(path string, viewer bool, want int) *httptest.ResponseRecorder {
				t.Helper()
				req := authed(httptest.NewRequest(http.MethodGet, path, nil))
				if viewer {
					req = req.WithContext(context.WithValue(req.Context(), workspaceKey{}, accounts.Session{User: accounts.User{Role: accounts.Viewer}}))
				}
				rec := httptest.NewRecorder()
				router.ServeHTTP(rec, req)
				if rec.Code != want {
					t.Fatalf("status %d, want %d", rec.Code, want)
				}
				return rec
			}
			capabilities := get("/v1/formats", false, 200).Header()
			if capabilities.Get("X-Octoconv-Media-Source") != "v1" {
				t.Fatal("test requires a media-capable store")
			}
			if capabilities.Get(header) != "v1" || get("/v1/formats", true, 200).Header().Get(header) != "" {
				t.Fatalf("unexpected source capability for %s", format)
			}
			prefix := "/v1/jobs/" + id.String()
			path := prefix + "/source"
			get(path, true, 404)
			get(prefix+"/media-source", false, 404)
			job.ClientID = uuid.New()
			get(path, false, 404)
			job.ClientID = resolver.client.ID
			repo.inputs[0].SizeBytes = limit + 1
			get(path, false, 413)
			repo.inputs[0] = in
			repo.inputs[0].Ordinal = 1
			get(path, false, 404)
			repo.inputs[0] = in
			repo.inputs[0].Format = "xlsm"
			get(path, false, 404)
			repo.inputs[0] = in
			repo.inputs[0].ObjectKey = storage.InputKey(uuid.New(), 0, in.Filename)
			get(path, false, 404)
			if store.reads != 0 || store.probes != 0 || store.calls != 0 {
				t.Fatal("invalid source accessed storage")
			}
			repo.inputs[0] = in
			res := get(path, false, 200)
			if !bytes.Equal(res.Body.Bytes(), data) || res.Header().Get("Content-Type") != "application/octet-stream" || res.Header().Get("X-Content-Type-Options") != "nosniff" {
				t.Fatal("expected original bytes as an opaque attachment")
			}
		})
	}
}
