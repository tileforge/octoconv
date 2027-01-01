package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/tileforge/octoconv/internal/accounts"
	"github.com/tileforge/octoconv/internal/jobs"
	"github.com/tileforge/octoconv/internal/library"
	"github.com/tileforge/octoconv/internal/storage"
)

type libraryResponse struct {
	*httptest.ResponseRecorder
	deadlines []time.Time
}

func (w *libraryResponse) SetWriteDeadline(deadline time.Time) error {
	w.deadlines = append(w.deadlines, deadline)
	return nil
}

type libraryStoreFake struct {
	repeatStoreFake
	indexes    map[uuid.UUID][]byte
	versions   map[uuid.UUID]string
	copies     int
	conflict   bool
	failRemove bool
}

func libraryFake() *libraryStoreFake {
	return &libraryStoreFake{repeatStoreFake: repeatStoreFake{available: true, dataByKey: map[string][]byte{}}, indexes: map[uuid.UUID][]byte{}, versions: map[uuid.UUID]string{}}
}
func (s *libraryStoreFake) ReadLibraryIndex(_ context.Context, id uuid.UUID) ([]byte, string, error) {
	return s.indexes[id], s.versions[id], nil
}
func (s *libraryStoreFake) WriteLibraryIndex(_ context.Context, id uuid.UUID, b []byte, etag string) (bool, error) {
	if s.conflict {
		s.conflict = false
		return false, nil
	}
	if s.versions[id] != etag {
		return false, nil
	}
	s.indexes[id] = b
	s.versions[id] = uuid.NewString()
	return true, nil
}
func (s *libraryStoreFake) Upload(_ context.Context, key string, r io.Reader, _ int64, _ string) error {
	data, err := io.ReadAll(r)
	s.dataByKey[key] = data
	return err
}
func (s *libraryStoreFake) Copy(_ context.Context, from, to string) error {
	s.copies++
	data, ok := s.dataByKey[from]
	if !ok {
		return storage.ErrNotFound
	}
	s.dataByKey[to] = bytes.Clone(data)
	return nil
}
func (s *libraryStoreFake) ObjectExists(_ context.Context, key string) (bool, error) {
	_, ok := s.dataByKey[key]
	return ok, nil
}

func (s *libraryStoreFake) Download(_ context.Context, key string) (io.ReadCloser, error) {
	data, ok := s.dataByKey[key]
	if !ok {
		return nil, storage.ErrNotFound
	}
	return io.NopCloser(bytes.NewReader(data)), nil
}

func (s *libraryStoreFake) ObjectSize(_ context.Context, key string) (int64, error) {
	b, ok := s.dataByKey[key]
	if !ok {
		return 0, storage.ErrNotFound
	}
	return int64(len(b)), nil
}
func (s *libraryStoreFake) Remove(_ context.Context, key string) error {
	if s.failRemove {
		return errors.New("temporary")
	}
	delete(s.dataByKey, key)
	return nil
}

func TestLibrary(t *testing.T) {
	id := uuid.New()
	key := storage.InputKey(id, 0, "detail.png")
	data := pngBytesFixture()
	job := &jobs.Job{ID: id, Status: jobs.StatusDone, SourceFormat: "png", TargetFormat: "jpg"}
	repo := &repeatRepoFake{fakeRepo: fakeRepo{getJob: job}, inputs: []jobs.Input{{Filename: "detail.png", Format: "png", ObjectKey: key, SizeBytes: int64(len(data))}}}
	store := libraryFake()
	store.dataByKey[key] = data
	srv, resolver := newTestServer(repo, store, &fakeQueue{})
	srv.SetCapabilityCatalog(imageCatalog())
	job.ClientID = resolver.client.ID
	router := srv.Routes()
	viewer := false
	send := func(method, path string, body any, want int) *httptest.ResponseRecorder {
		t.Helper()
		var raw []byte
		if file, ok := body.([]byte); ok {
			raw = file
		} else if body != nil {
			raw, _ = json.Marshal(body)
		}
		req := authed(httptest.NewRequest(method, "/v1/"+path, bytes.NewReader(raw)))
		if viewer {
			req = req.WithContext(context.WithValue(req.Context(), workspaceKey{}, accounts.Session{User: accounts.User{Role: accounts.Viewer}}))
		}
		req.Header.Set("Content-Type", "application/octet-stream")
		req.Header.Set("X-Octoconv-Filename", "sample.png")
		rec := httptest.NewRecorder()
		wrapped := &libraryResponse{ResponseRecorder: rec}
		start := time.Now()
		router.ServeHTTP(wrapped, req)
		if want == 200 && strings.HasSuffix(path, "/content") {
			values := wrapped.deadlines
			if len(values) < 2 || values[0].Before(start) || values[0].After(time.Now().Add(2*time.Minute)) || !values[len(values)-1].IsZero() {
				t.Fatalf("missing or unreleased library write deadline: %v", values)
			}
		}
		if rec.Code != want {
			t.Fatalf("%s %s returned %d instead of %d: %.240s", method, path, rec.Code, want, rec.Body.String())
		}
		return rec
	}
	create := func(endpoint string, body any) library.Entry {
		t.Helper()
		var result library.Entry
		if err := json.Unmarshal(send("POST", "library/"+endpoint, body, 201).Body.Bytes(), &result); err != nil {
			t.Fatal(err)
		}
		if result.ID == "" || result.Version == "" {
			t.Fatal("missing identity")
		}
		return result
	}
	features := send("GET", "formats", nil, 200).Header()
	if features.Get("X-Octoconv-Library") != "write" || features.Get("X-Octoconv-Library-Previews") != "v1" {
		t.Fatal("missing capability")
	}
	folder := create("folders", map[string]string{"name": "Проект"})
	send("POST", "library/folders", map[string]string{"name": "проект"}, 409)
	send("POST", "library/folders", map[string]string{"name": "../bad"}, 422)
	args := map[string]any{"job_id": id, "ordinal": 0, "side": "source", "folder_id": folder.ID}
	repo.inputs[0].ObjectKey = "uploads/other/0-detail.png"
	send("POST", "library/files", args, 404)
	repo.inputs[0].ObjectKey = key
	foreign := uuid.New()
	resolver.client.ID = foreign
	send("POST", "library/files", args, 404)
	resolver.client.ID = job.ClientID
	if store.copies != 0 {
		t.Fatal("unauthorized copy")
	}
	store.conflict = true
	source := create("files", args)
	delete(store.dataByKey, key)
	url := "library/" + source.ID
	rec := send("GET", url+"/content", nil, 200)
	if !bytes.Equal(rec.Body.Bytes(), data) || rec.Header().Get("Content-Type") != "application/octet-stream" || rec.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Fatal("expected a separate opaque copy")
	}
	send("DELETE", "library/"+folder.ID+"?version="+folder.Version, nil, 409)
	changes := map[string]any{"version": source.Version, "folder_id": "", "favorite": true, "name": "Сборка.png"}
	send("PUT", url, changes, 200)
	send("PUT", url, changes, 409)
	page := send("GET", "library?favorites=true&q=.png", nil, 200).Body.String()
	if !strings.Contains(page, "Сборка.png") || strings.Contains(page, "library/") {
		t.Fatal(page)
	}
	send("DELETE", "library/"+folder.ID+"?version="+folder.Version, nil, 204)
	create("upload", data)
	send("POST", "library/upload", []byte{}, 400)
	send("POST", url+"/jobs", map[string]string{"operation": "convert", "target": "webp"}, 202)
	if repo.created == nil || repo.created.ID == id || repo.created.TargetFormat != "webp" || !strings.HasPrefix(repo.created.Inputs[0].ObjectKey, "uploads/") {
		t.Fatal("expected a fresh, validated job")
	}
	args["side"] = "result"
	args["ordinal"] = 3
	args["folder_id"] = ""
	resultKey := storage.AcceptedOutputKey(id, uuid.New(), 3, strings.Repeat("a", 64))
	repo.outputs = []jobs.Output{{Ordinal: 3, Role: "report", Format: "json", Filename: "report.json", ObjectKey: key, SizeBytes: 2}}
	send("POST", "library/files", args, 404)
	repo.outputs[0].ObjectKey = resultKey
	store.dataByKey[resultKey] = []byte("{}")
	result := create("files", args)
	resolver.client.ID = foreign
	if strings.Contains(send("GET", "library", nil, 200).Body.String(), "report") {
		t.Fatal("leaked metadata")
	}
	send("GET", url+"/content", nil, 404)
	send("POST", url+"/jobs", map[string]string{"operation": "convert", "target": "webp"}, 404)
	send("DELETE", "library/"+result.ID+"?version="+result.Version, nil, 404)
	resolver.client.ID = job.ClientID
	viewer = true
	features = send("GET", "formats", nil, 200).Header()
	if features.Get("X-Octoconv-Library") != "read" || features.Get("X-Octoconv-Library-Previews") != "" {
		t.Fatal("expected read only")
	}
	list := send("GET", "library", nil, 200).Body.String()
	if strings.Contains(list, ".png") || !strings.Contains(list, "report.json") {
		t.Fatal(list)
	}
	send("GET", url+"/content", nil, 404)
	send("GET", "library/"+result.ID+"/content", nil, 200)
	send("POST", url+"/jobs", map[string]string{"operation": "convert", "target": "webp"}, 404)
	send("POST", "library/upload", data, 404)
	viewer = false
	store.failRemove = true
	send("DELETE", "library/"+result.ID+"?version="+result.Version, nil, 204)
	send("GET", "library/"+result.ID+"/content", nil, 404)
	store.failRemove = false
	create("folders", map[string]string{"name": "Новая"})
	if len(store.dataByKey[resultKey]) != 2 || store.copies != 2 {
		t.Fatal("original changed")
	}
	for key := range store.dataByKey {
		if strings.HasSuffix(key, "/"+result.ID) {
			t.Fatal("failed cleanup was not retried")
		}
	}
}

func TestLibraryPagination(t *testing.T) {
	ctx := t.Context()
	l := library.Library{Client: uuid.New(), Store: libraryFake()}
	for i := range library.PageSize + 1 {
		_, err := l.Add(ctx, library.Entry{Name: strconv.Itoa(i) + ".txt", Kind: library.Upload, Format: "txt", Size: 1}, func(key string) error {
			return l.Store.(*libraryStoreFake).Upload(ctx, key, strings.NewReader("x"), 1, "")
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	p, err := l.List(ctx, library.Filter{Offset: library.PageSize})
	if err != nil || len(p.Files) != 1 || p.Total != library.PageSize+1 || p.Files[0].Name != "0.txt" {
		t.Fatalf("%+v %v", p, err)
	}
}

func TestLibraryAttachmentReusable(t *testing.T) {
	id := uuid.New()
	key := storage.InputKey(id, 1, "figure.PNG")
	data := pngBytesFixture()
	job := &jobs.Job{ID: id, Status: jobs.StatusDone, SourceFormat: "latex", TargetFormat: "pdf"}
	repo := &repeatRepoFake{fakeRepo: fakeRepo{getJob: job}, inputs: []jobs.Input{
		{Filename: "main.tex", ObjectKey: storage.InputKey(id, 0, "main.tex"), Format: "latex"},
		{Ordinal: 1, Filename: "figure.PNG", ObjectKey: key, SizeBytes: int64(len(data))},
	}}
	store := libraryFake()
	store.dataByKey[key] = data
	srv, resolver := newTestServer(repo, store, &fakeQueue{})
	srv.SetCapabilityCatalog(imageCatalog())
	job.ClientID = resolver.client.ID
	router := srv.Routes()
	post := func(path, body string, want int) []byte {
		t.Helper()
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, authed(httptest.NewRequest("POST", "/v1/library/"+path, strings.NewReader(body))))
		if rec.Code != want {
			t.Fatalf("status %d, want %d: %.140s", rec.Code, want, rec.Body.String())
		}
		return rec.Body.Bytes()
	}
	raw := post("files", `{"side":"source","job_id":"`+id.String()+`","ordinal":1,"folder_id":""}`, 201)
	var item library.Entry
	if err := json.Unmarshal(raw, &item); err != nil {
		t.Fatal(err)
	}
	delete(store.dataByKey, key)
	post(item.ID+"/jobs", `{"operation":"convert","target":"webp"}`, 202)
	if item.Format != "png" || repo.created == nil || repo.created.SourceFormat != "png" || repo.created.TargetFormat != "webp" {
		t.Fatal("attached PNG was not independently reusable")
	}
}

func TestLibraryArchive(t *testing.T) {
	repo := &repeatRepoFake{}
	store := libraryFake()
	srv, resolver := newTestServer(repo, store, &fakeQueue{})
	srv.SetCapabilityCatalog(&fakeCatalog{found: true, match: archiveMatch(t)})
	lib := library.Library{Client: resolver.client.ID, Store: store}
	data := "saved note"
	e, err := lib.Add(t.Context(), library.Entry{Kind: library.Upload, Name: "note.txt", Format: "txt", Size: int64(len(data))}, func(key string) error {
		return store.Upload(t.Context(), key, strings.NewReader(data), int64(len(data)), "")
	})
	if err != nil {
		t.Fatal(err)
	}
	router := srv.Routes()
	pack := func(want int) {
		t.Helper()
		rec := httptest.NewRecorder()
		req := httptest.NewRequest("POST", "/v1/library/"+e.ID+"/jobs", strings.NewReader(`{"operation":"archive","target":"zip"}`))
		router.ServeHTTP(rec, authed(req))
		if rec.Code != want {
			t.Fatalf("status %d, want %d: %.150s", rec.Code, want, rec.Body.String())
		}
	}
	pack(202)
	if repo.created == nil || repo.created.SourceFormat != archiveSourceFormat || repo.created.Operation != "archive" ||
		repo.created.TargetFormat != "zip" || len(repo.created.Inputs) != 1 || repo.created.Inputs[0].Filename != "note.txt" ||
		repo.created.Inputs[0].Format != "txt" || string(store.dataByKey[repo.created.Inputs[0].ObjectKey]) != data {
		t.Fatal("archive must contain the exact saved file")
	}
	delete(store.dataByKey, lib.Key(e.ID))
	repo.created = nil
	pack(409)
	if repo.created != nil {
		t.Fatal("missing object admitted")
	}
}
