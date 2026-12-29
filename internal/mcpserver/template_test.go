package mcpserver

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func TestTemplateMCP(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	paths := []string{"form.docx", "values.json", "holder.png"}
	for _, name := range paths {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(name), 0600); err != nil {
			t.Fatal(err)
		}
	}
	in := ConvertFileInput{Operation: "template", Path: filepath.Join(dir, paths[0]), DataPath: filepath.Join(dir, paths[1]),
		ImagePaths: []string{filepath.Join(dir, paths[2])}}
	parts, err := in.templateFiles()
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseMultipartForm(4096); err != nil {
			t.Error(err)
			return
		}
		defer r.MultipartForm.RemoveAll()
		files := r.MultipartForm.File["file"]
		if len(files) != 3 || r.FormValue("operation") != "template" {
			t.Error("missing template parts")
			return
		}
		for i, fh := range files {
			f, err := fh.Open()
			if err != nil {
				t.Error(err)
				return
			}
			payload, err := io.ReadAll(f)
			f.Close()
			if err != nil || string(payload) != paths[i] || fh.Filename != paths[i] {
				t.Error("bad template part")
			}
		}
		w.WriteHeader(202)
		_, _ = io.WriteString(w, `{"job_id":"demo","status":"queued"}`)
	}))
	defer server.Close()
	client := newTestClient(t, Config{BaseURL: server.URL, APIKey: testAPIKey, OutputDir: dir})
	req := CreateRequest{FilePath: in.Path, TemplateFiles: parts, Operation: "template", Target: "pdf"}
	if id, err := client.CreateJob(t.Context(), req); id != "demo" || err != nil {
		t.Fatalf("job %q: %v", id, err)
	}
	in.Operation = "convert"
	if _, err := in.templateFiles(); err == nil {
		t.Fatal("unrelated operation accepted attachments")
	}
}

func TestCompareMCP(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	paths := []string{"old.stp", "new.step"}
	for _, name := range paths {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(name), 0600); err != nil {
			t.Fatal(err)
		}
	}
	req := CreateRequest{Operation: "compare", FilePath: filepath.Join(dir, paths[0]), RevisionPath: filepath.Join(dir, paths[1]), Target: "glb", Opts: `{"align":true}`}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseMultipartForm(4096); err != nil {
			t.Error(err)
			return
		}
		defer r.MultipartForm.RemoveAll()
		files := r.MultipartForm.File["file"]
		if len(files) != 2 || r.FormValue("operation") != "compare" || r.FormValue("opts") != req.Opts {
			t.Error("missing revisions")
			return
		}
		for i, fh := range files {
			f, err := fh.Open()
			if err != nil {
				t.Error(err)
				return
			}
			payload, err := io.ReadAll(f)
			f.Close()
			if err != nil || string(payload) != paths[i] || fh.Filename != paths[i] {
				t.Error("bad revision")
			}
		}
		w.WriteHeader(202)
		_, _ = io.WriteString(w, `{"job_id":"demo","status":"queued"}`)
	}))
	defer server.Close()
	client := newTestClient(t, Config{BaseURL: server.URL, APIKey: testAPIKey, OutputDir: dir})
	if id, err := client.CreateJob(t.Context(), req); id != "demo" || err != nil {
		t.Fatalf("job %q: %v", id, err)
	}
	req.RevisionPath = ""
	if _, err := client.CreateJob(t.Context(), req); err == nil {
		t.Fatal("accepted missing revision")
	}
}
