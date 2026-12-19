package api

import (
	"bytes"
	"encoding/json"
	"maps"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/tileforge/octoconv/internal/convert"
	"github.com/tileforge/octoconv/internal/errcode"
)

func postCADJobWithOpts(t *testing.T, repo *fakeRepo, store *fakeStorage, q *fakeQueue, opts string) *httptest.ResponseRecorder {
	t.Helper()
	srv, _ := newTestServer(repo, store, q)
	admitCADCatalog(srv)
	body, ct := multipartBodyWithOpts(t, "in.step", "stl", readCADFixture(t, "public/LM8UU.step"), opts)
	req := authed(httptest.NewRequest(http.MethodPost, "/v1/jobs", body))
	req.Header.Set("Content-Type", ct)
	rec := httptest.NewRecorder()
	srv.Routes().ServeHTTP(rec, req)
	return rec
}

func TestCreateJobCADOptsRejections(t *testing.T) {
	cases := []struct {
		name string
		opts string
		code string
	}{
		{"unknown value", `{"quality":"ultra"}`, errcode.InvalidOptions},
		{"unknown key", `{"scale":2}`, errcode.InvalidOptions},
		{"bad view value", `{"view":"diagonal"}`, errcode.InvalidOptions},
		{"fractional size", `{"size":1280.5}`, errcode.InvalidOptions},
		{"string size", `{"size":"1280"}`, errcode.InvalidOptions},
		{"zero size", `{"size":0}`, errcode.InvalidOptions},
		{"duplicate key", `{"quality":"fine","quality":"draft"}`, errcode.InvalidOptions},
		{"trailing bytes", `{"quality":"fine"} {}`, errcode.InvalidOptions},
		{"view on convert", `{"view":"iso"}`, errcode.OptsNotApplicable},
		{"size on convert", `{"size":512}`, errcode.OptsNotApplicable},
		{"background on convert", `{"background":"transparent"}`, errcode.OptsNotApplicable},
		{"unit on convert", `{"assume_unit":"inch"}`, errcode.OptsNotApplicable},
		{"dimensions on convert", `{"dimensions":true}`, errcode.OptsNotApplicable},
		{"dimensions false on convert", `{"dimensions":false}`, errcode.OptsNotApplicable},
		{"progressive on convert", `{"progressive":true}`, errcode.OptsNotApplicable},
		{"non-boolean progressive", `{"progressive":1}`, errcode.InvalidOptions},
		{"mode on convert", `{"render_mode":"technical"}`, errcode.OptsNotApplicable},
		{"unknown mode", `{"render_mode":"draft"}`, errcode.InvalidOptions},
		{"null mode", `{"render_mode":null}`, errcode.InvalidOptions},
		{"material on convert", `{"material":"steel"}`, errcode.OptsNotApplicable},
		{"color on convert", `{"color":"black"}`, errcode.OptsNotApplicable},
		{"finish on convert", `{"finish":"anodized"}`, errcode.OptsNotApplicable},
		{"unknown material", `{"material":"gold"}`, errcode.InvalidOptions},
		{"non-string color", `{"color":123}`, errcode.InvalidOptions},
		{"null finish", `{"finish":null}`, errcode.InvalidOptions},
		{"dimensions string", `{"dimensions":"true"}`, errcode.InvalidOptions},
		{"dimensions null", `{"dimensions":null}`, errcode.InvalidOptions},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			repo, store, q := &fakeRepo{}, &fakeStorage{}, &fakeQueue{}
			rec := postCADJobWithOpts(t, repo, store, q, tc.opts)
			if rec.Code != http.StatusUnprocessableEntity {
				t.Fatalf("status = %d, want 422; body=%s", rec.Code, rec.Body.String())
			}
			if !strings.Contains(rec.Body.String(), `"code":"`+tc.code+`"`) {
				t.Errorf("body = %s, want code %s", rec.Body.String(), tc.code)
			}
			if store.uploaded || store.uploadCalls != 0 {
				t.Error("rejected opts must not reach storage.Upload")
			}
			if repo.created != nil {
				t.Error("rejected opts must not create a job")
			}
			if q.enqueueCalls != 0 {
				t.Errorf("enqueueCalls = %d, want 0", q.enqueueCalls)
			}
		})
	}
}

func TestCreateJobCADDimensionsRequireUpdatedManifest(t *testing.T) {
	for _, raw := range []string{`{"dimensions":false}`, `{"dimensions":true}`} {
		repo, store, q := &fakeRepo{}, &fakeStorage{}, &fakeQueue{}
		rec := postCADRender(t, repo, store, q, "in.step", readCADFixture(t, "public/LM8UU.step"), raw)
		assertRenderRefusedBeforeAnySideEffect(t, rec, repo, store, q, errcode.OptsNotApplicable)
	}
}

func TestCreateJobCADQualityIsRefused(t *testing.T) {
	repo, store, q := &fakeRepo{}, &fakeStorage{}, &fakeQueue{}
	rec := postCADJobWithOpts(t, repo, store, q, "  {\n \"quality\" : \"fine\" }  ")
	assertRenderRefusedBeforeAnySideEffect(t, rec, repo, store, q, errcode.OptsNotApplicable)
}

func postCADRender(t *testing.T, repo *fakeRepo, store *fakeStorage, q *fakeQueue, filename string, data []byte, opts string) *httptest.ResponseRecorder {
	t.Helper()
	srv, _ := newTestServer(repo, store, q)
	admitCADCatalog(srv)
	return postCADRenderOnServer(t, srv, filename, data, opts)
}

func postCADRenderOnServer(t *testing.T, srv *Server, filename string, data []byte, opts string) *httptest.ResponseRecorder {
	t.Helper()
	var b bytes.Buffer
	w := multipart.NewWriter(&b)
	fw, err := w.CreateFormFile("file", filename)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = fw.Write(data)
	_ = w.WriteField("target", "png")
	_ = w.WriteField("operation", "render")
	if opts != "" {
		_ = w.WriteField("opts", opts)
	}
	_ = w.Close()
	req := authed(httptest.NewRequest(http.MethodPost, "/v1/jobs", &b))
	req.Header.Set("Content-Type", w.FormDataContentType())
	rec := httptest.NewRecorder()
	srv.Routes().ServeHTTP(rec, req)
	return rec
}

func assertRenderRefusedBeforeAnySideEffect(t *testing.T, rec *httptest.ResponseRecorder, repo *fakeRepo, store *fakeStorage, q *fakeQueue, code string) {
	t.Helper()
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("status = %d, want 422; body=%s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"code":"`+code+`"`) {
		t.Errorf("body = %s, want code %s", rec.Body.String(), code)
	}
	if store.uploaded || store.uploadCalls != 0 || repo.created != nil || q.enqueueCalls != 0 {
		t.Errorf("a refused render must not upload, create or enqueue: uploadCalls=%d created=%v enqueueCalls=%d", store.uploadCalls, repo.created != nil, q.enqueueCalls)
	}
}

func TestCreateJobRenderInvalidViewIsInvalidOptions(t *testing.T) {
	repo, store, q := &fakeRepo{}, &fakeStorage{}, &fakeQueue{}
	rec := postCADRender(t, repo, store, q, "in.step", readCADFixture(t, "public/LM8UU.step"), `{"view":"diagonal"}`)
	assertRenderRefusedBeforeAnySideEffect(t, rec, repo, store, q, errcode.InvalidOptions)
}

func TestCreateJobRenderOfAnSTLWithQualityIsOptsNotApplicable(t *testing.T) {
	repo, store, q := &fakeRepo{}, &fakeStorage{}, &fakeQueue{}
	rec := postCADRender(t, repo, store, q, "in.stl", readCADFixture(t, "public/nasa-hubble-all-pieces.stl"), `{"quality":"fine"}`)
	assertRenderRefusedBeforeAnySideEffect(t, rec, repo, store, q, errcode.OptsNotApplicable)
}

func TestCreateJobRenderIsAcceptedForEachCADSource(t *testing.T) {
	cases := []struct {
		name     string
		filename string
		fixture  string
		source   string
	}{
		{"step", "in.step", "public/LM8UU.step", "step"},
		{"iges", "in.iges", "synthetic/surfaces_only.iges", "iges"},
		{"stl", "in.stl", "public/nasa-hubble-all-pieces.stl", "stl"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			repo, store, q := &fakeRepo{}, &fakeStorage{}, &fakeQueue{}
			rec := postCADRender(t, repo, store, q, tc.filename, readCADFixture(t, tc.fixture), "")
			if rec.Code != http.StatusAccepted {
				t.Fatalf("status = %d, want 202; body=%s", rec.Code, rec.Body.String())
			}
			assertAdmittedCAD(t, repo, q, convert.OperationRender, tc.source, "png", "octoconv.render.cad")
			if store.uploadCalls != 1 {
				t.Errorf("uploadCalls = %d, want 1", store.uploadCalls)
			}
		})
	}
}

func TestCreateJobRenderOptionsRequireUpdatedManifest(t *testing.T) {
	cases := []struct {
		name     string
		filename string
		fixture  string
		opts     string
	}{
		{"step", "in.step", "public/LM8UU.step", ` { "size" : 512, "view":"top" }`},
		{"mode", "in.step", "public/LM8UU.step", `{"render_mode":"realistic"}`},
		{"surface", "in.step", "public/LM8UU.step", `{"material":"copper","color":"black","finish":"polished"}`},
		{"iges", "in.iges", "synthetic/surfaces_only.iges", `{"quality":"draft"}`},
		{"stl", "in.stl", "public/nasa-hubble-all-pieces.stl", `{"background":"transparent"}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			repo, store, q := &fakeRepo{}, &fakeStorage{}, &fakeQueue{}
			rec := postCADRender(t, repo, store, q, tc.filename, readCADFixture(t, tc.fixture), tc.opts)
			assertRenderRefusedBeforeAnySideEffect(t, rec, repo, store, q, errcode.OptsNotApplicable)
		})
	}
}

func postDXFJob(t *testing.T, repo *fakeRepo, store *fakeStorage, q *fakeQueue, target, operation, opts string) *httptest.ResponseRecorder {
	t.Helper()
	srv, _ := newTestServer(repo, store, q)
	admitCADCatalog(srv)
	var b bytes.Buffer
	w := multipart.NewWriter(&b)
	fw, err := w.CreateFormFile("file", "drawing.dxf")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = fw.Write(readCADFixture(t, "synthetic/legacy_cp1251.dxf"))
	_ = w.WriteField("target", target)
	if operation != "" {
		_ = w.WriteField("operation", operation)
	}
	if opts != "" {
		_ = w.WriteField("opts", opts)
	}
	_ = w.Close()
	req := authed(httptest.NewRequest(http.MethodPost, "/v1/jobs", &b))
	req.Header.Set("Content-Type", w.FormDataContentType())
	rec := httptest.NewRecorder()
	srv.Routes().ServeHTTP(rec, req)
	return rec
}

func TestCreateJobDXFRenderViewOrQualityIsOptsNotApplicable(t *testing.T) {
	for _, opts := range []string{
		`{"view":"top"}`,
		`{"quality":"fine"}`,
		`{"size":512,"view":"iso"}`,
		`{"background":"transparent","quality":"draft"}`,
		`{"dimensions":true}`,
		`{"dimensions":false}`,
		`{"render_mode":"technical"}`,
		`{"material":"copper"}`,
		`{"color":"blue"}`,
		`{"finish":"matte_powder_coat"}`,
	} {
		t.Run(opts, func(t *testing.T) {
			repo, store, q := &fakeRepo{}, &fakeStorage{}, &fakeQueue{}
			rec := postDXFJob(t, repo, store, q, "png", "render", opts)
			assertRenderRefusedBeforeAnySideEffect(t, rec, repo, store, q, errcode.OptsNotApplicable)
		})
	}
}

func TestCreateJobDXFRenderInvalidViewIsInvalidOptions(t *testing.T) {
	repo, store, q := &fakeRepo{}, &fakeStorage{}, &fakeQueue{}
	rec := postDXFJob(t, repo, store, q, "png", "render", `{"view":"sideways"}`)
	assertRenderRefusedBeforeAnySideEffect(t, rec, repo, store, q, errcode.InvalidOptions)
}

func TestCreateJobDXFConvertWithAnyOptionIsOptsNotApplicable(t *testing.T) {
	cases := []struct {
		target string
		opts   string
	}{
		{"svg", `{"size":1024}`},
		{"svg", `{"quality":"fine"}`},
		{"svg", `{"assume_unit":"mm"}`},
		{"pdf", `{"background":"transparent"}`},
		{"pdf", `{"view":"top"}`},
		{"pdf", `{"quality":"draft"}`},
	}
	for _, tc := range cases {
		t.Run(tc.target+" "+tc.opts, func(t *testing.T) {
			repo, store, q := &fakeRepo{}, &fakeStorage{}, &fakeQueue{}
			rec := postDXFJob(t, repo, store, q, tc.target, "", tc.opts)
			assertRenderRefusedBeforeAnySideEffect(t, rec, repo, store, q, errcode.OptsNotApplicable)
		})
	}
}

func TestCreateJobDXFConvertWithoutOptionsUsesProtocol(t *testing.T) {
	for _, target := range []string{"pdf", "svg"} {
		t.Run(target, func(t *testing.T) {
			repo, store, q := &fakeRepo{}, &fakeStorage{}, &fakeQueue{}
			rec := postDXFJob(t, repo, store, q, target, "", "")
			if rec.Code != http.StatusAccepted {
				t.Fatalf("status = %d, want 202; body=%s", rec.Code, rec.Body.String())
			}
			assertAdmittedCAD(t, repo, q, convert.OperationConvert, "dxf", target, "octoconv.convert.caddraw")
			if store.uploadCalls != 1 {
				t.Errorf("uploadCalls = %d, want 1", store.uploadCalls)
			}
		})
	}
}

func TestCreateJobDXFRenderWithoutOptionsUsesProtocol(t *testing.T) {
	repo, store, q := &fakeRepo{}, &fakeStorage{}, &fakeQueue{}
	rec := postDXFJob(t, repo, store, q, "png", "render", "")
	if rec.Code != http.StatusAccepted {
		t.Fatalf("status = %d, want 202; body=%s", rec.Code, rec.Body.String())
	}
	assertAdmittedCAD(t, repo, q, convert.OperationRender, "dxf", "png", "octoconv.render.caddraw")
	if store.uploadCalls != 1 {
		t.Errorf("uploadCalls = %d, want 1", store.uploadCalls)
	}
}

func TestCreateJobDXFRenderWithSizeBackgroundAndUnitIsRefused(t *testing.T) {
	repo, store, q := &fakeRepo{}, &fakeStorage{}, &fakeQueue{}
	rec := postDXFJob(t, repo, store, q, "png", "render", " {\n \"assume_unit\" : \"mm\", \"background\":\"transparent\",  \"size\": 2048 } ")
	assertRenderRefusedBeforeAnySideEffect(t, rec, repo, store, q, errcode.OptsNotApplicable)
}

func postDWGJob(t *testing.T, repo *fakeRepo, store *fakeStorage, q *fakeQueue, target, operation, opts string) *httptest.ResponseRecorder {
	t.Helper()
	srv, _ := newTestServer(repo, store, q)
	admitCADCatalog(srv)
	var b bytes.Buffer
	w := multipart.NewWriter(&b)
	fw, err := w.CreateFormFile("file", "drawing.dwg")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = fw.Write(readCADFixture(t, "reject/dwg_ac1027.dwg"))
	_ = w.WriteField("target", target)
	if operation != "" {
		_ = w.WriteField("operation", operation)
	}
	if opts != "" {
		_ = w.WriteField("opts", opts)
	}
	_ = w.Close()
	req := authed(httptest.NewRequest(http.MethodPost, "/v1/jobs", &b))
	req.Header.Set("Content-Type", w.FormDataContentType())
	rec := httptest.NewRecorder()
	srv.Routes().ServeHTTP(rec, req)
	return rec
}

func TestCreateJobDWGConvertWithoutOptionsUsesProtocol(t *testing.T) {
	for _, target := range []string{"pdf", "svg", "png"} {
		t.Run(target, func(t *testing.T) {
			repo, store, q := &fakeRepo{}, &fakeStorage{}, &fakeQueue{}
			rec := postDWGJob(t, repo, store, q, target, "", "")
			if rec.Code != http.StatusAccepted {
				t.Fatalf("status = %d, want 202; body=%s", rec.Code, rec.Body.String())
			}
			assertAdmittedCAD(t, repo, q, convert.OperationConvert, "dwg", target, "octoconv.convert.caddraw")
			if store.uploadCalls != 1 {
				t.Errorf("uploadCalls = %d, want 1", store.uploadCalls)
			}
		})
	}
}

func TestCreateJobDWGRenderWithoutOptionsUsesProtocol(t *testing.T) {
	repo, store, q := &fakeRepo{}, &fakeStorage{}, &fakeQueue{}
	rec := postDWGJob(t, repo, store, q, "png", "render", "")
	if rec.Code != http.StatusAccepted {
		t.Fatalf("status = %d, want 202; body=%s", rec.Code, rec.Body.String())
	}
	assertAdmittedCAD(t, repo, q, convert.OperationRender, "dwg", "png", "octoconv.render.caddraw")
	if store.uploadCalls != 1 {
		t.Errorf("uploadCalls = %d, want 1", store.uploadCalls)
	}
}

func TestCreateJobDWGConvertWithAnyOptionIsOptsNotApplicable(t *testing.T) {
	cases := []struct {
		target string
		opts   string
	}{
		{"svg", `{"size":1024}`},
		{"svg", `{"quality":"fine"}`},
		{"svg", `{"assume_unit":"mm"}`},
		{"pdf", `{"background":"transparent"}`},
		{"pdf", `{"view":"top"}`},
		{"pdf", `{"quality":"draft"}`},
		{"png", `{"size":1024}`},
	}
	for _, tc := range cases {
		t.Run(tc.target+" "+tc.opts, func(t *testing.T) {
			repo, store, q := &fakeRepo{}, &fakeStorage{}, &fakeQueue{}
			rec := postDWGJob(t, repo, store, q, tc.target, "", tc.opts)
			assertRenderRefusedBeforeAnySideEffect(t, rec, repo, store, q, errcode.OptsNotApplicable)
		})
	}
}

func TestCreateJobDWGRenderViewOrQualityIsOptsNotApplicable(t *testing.T) {
	for _, opts := range []string{
		`{"view":"top"}`,
		`{"quality":"fine"}`,
		`{"size":512,"view":"iso"}`,
		`{"background":"transparent","quality":"draft"}`,
		`{"dimensions":true}`,
		`{"dimensions":false}`,
		`{"render_mode":"technical"}`,
		`{"material":"copper"}`,
		`{"color":"blue"}`,
		`{"finish":"matte_powder_coat"}`,
	} {
		t.Run(opts, func(t *testing.T) {
			repo, store, q := &fakeRepo{}, &fakeStorage{}, &fakeQueue{}
			rec := postDWGJob(t, repo, store, q, "png", "render", opts)
			assertRenderRefusedBeforeAnySideEffect(t, rec, repo, store, q, errcode.OptsNotApplicable)
		})
	}
}

func TestCreateJobDWGRenderWithSizeBackgroundAndUnitIsRefused(t *testing.T) {
	repo, store, q := &fakeRepo{}, &fakeStorage{}, &fakeQueue{}
	rec := postDWGJob(t, repo, store, q, "png", "render", " {\n \"assume_unit\" : \"mm\", \"background\":\"transparent\",  \"size\": 2048 } ")
	assertRenderRefusedBeforeAnySideEffect(t, rec, repo, store, q, errcode.OptsNotApplicable)
}

func TestCreateJobCADRenderOptionsRejectUnknownCapabilityVersion(t *testing.T) {
	repo, store, q := &fakeRepo{}, &fakeStorage{}, &fakeQueue{}
	srv, _ := newTestServer(repo, store, q)
	match := cadMatch("octoconv.render.cad", convert.OperationRender)
	match.CapabilityVersion = 4
	srv.SetCapabilityCatalog(&fakeCatalog{found: true, match: match})
	rec := postCADRenderOnServer(t, srv, "in.step", readCADFixture(t, "synthetic/units_inch.step"), `{"material":"steel"}`)
	assertRenderRefusedBeforeAnySideEffect(t, rec, repo, store, q, errcode.OptsNotApplicable)
}

func TestCreateJobCADRenderModeRequiresManifestSupport(t *testing.T) {
	repo, store, q := &fakeRepo{}, &fakeStorage{}, &fakeQueue{}
	srv, _ := newTestServer(repo, store, q)
	match := cadMatch("octoconv.render.cad", convert.OperationRender)
	match.CapabilityVersion = 2
	match.ParameterSchema = []byte(`{"type":"object","additionalProperties":false,"properties":{"material":{"type":"string"}}}`)
	srv.SetCapabilityCatalog(&fakeCatalog{found: true, match: match})
	rec := postCADRenderOnServer(t, srv, "in.step", readCADFixture(t, "synthetic/units_inch.step"), `{"render_mode":"technical"}`)
	assertRenderRefusedBeforeAnySideEffect(t, rec, repo, store, q, errcode.InvalidOptions)
}

func TestCreateJobCADAutoViewRequiresManifestSupport(t *testing.T) {
	repo, store, q := &fakeRepo{}, &fakeStorage{}, &fakeQueue{}
	srv, _ := newTestServer(repo, store, q)
	match := cadMatch("octoconv.render.cad", convert.OperationRender)
	match.CapabilityVersion = 2
	match.ParameterSchema = []byte(`{"type":"object","additionalProperties":false,"properties":{"view":{"type":"string","enum":["iso","top"]}}}`)
	srv.SetCapabilityCatalog(&fakeCatalog{found: true, match: match})
	rec := postCADRenderOnServer(t, srv, "in.step", readCADFixture(t, "synthetic/units_inch.step"), `{"view":"auto"}`)
	assertRenderRefusedBeforeAnySideEffect(t, rec, repo, store, q, errcode.InvalidOptions)
}

func TestCreateJobCADRenderWithPublishedManifest(t *testing.T) {
	raw, err := os.ReadFile("../../docs/worker-protocol/examples/positive/manifest-cad-render.json")
	if err != nil {
		t.Fatal(err)
	}
	var manifest struct {
		Capabilities []struct {
			ID      string          `json:"id"`
			Version int             `json:"version"`
			Schema  json.RawMessage `json:"parameter_schema"`
		} `json:"capabilities"`
	}
	if err := json.Unmarshal(raw, &manifest); err != nil {
		t.Fatal(err)
	}
	if len(manifest.Capabilities) != 1 {
		t.Fatalf("expected one capability, got %d", len(manifest.Capabilities))
	}
	capability := manifest.Capabilities[0]
	match := cadMatch(capability.ID, convert.OperationRender)
	match.CapabilityVersion = capability.Version
	match.ParameterSchema = capability.Schema
	for _, source := range []string{"stl", "iges"} {
		t.Run(source+" rejects embedded STEP colors before dispatch", func(t *testing.T) {
			repo, store, q := &fakeRepo{}, &fakeStorage{}, &fakeQueue{}
			srv, _ := newTestServer(repo, store, q)
			srv.SetCapabilityCatalog(&fakeCatalog{found: true, match: match})
			fixture := map[string]string{"iges": "synthetic/surfaces_only.iges", "stl": "public/nasa-hubble-all-pieces.stl"}[source]
			rec := postCADRenderOnServer(t, srv, "in."+source, readCADFixture(t, fixture), `{"color":"source"}`)
			assertRenderRefusedBeforeAnySideEffect(t, rec, repo, store, q, errcode.OptsNotApplicable)
		})
	}
	t.Run("STL rejects solid overrides before dispatch", func(t *testing.T) {
		repo, store, q := &fakeRepo{}, &fakeStorage{}, &fakeQueue{}
		srv, _ := newTestServer(repo, store, q)
		srv.SetCapabilityCatalog(&fakeCatalog{found: true, match: match})
		stl := readCADFixture(t, "public/nasa-hubble-all-pieces.stl")
		rec := postCADRenderOnServer(t, srv, "in.stl", stl, `{"body_surfaces":[{"body":0,"color":"blue"}]}`)
		assertRenderRefusedBeforeAnySideEffect(t, rec, repo, store, q, errcode.OptsNotApplicable)
	})
	t.Run("STL rejects tessellation quality before dispatch", func(t *testing.T) {
		repo, store, q := &fakeRepo{}, &fakeStorage{}, &fakeQueue{}
		srv, _ := newTestServer(repo, store, q)
		srv.SetCapabilityCatalog(&fakeCatalog{found: true, match: match})
		stl := readCADFixture(t, "public/nasa-hubble-all-pieces.stl")
		rec := postCADRenderOnServer(t, srv, "in.stl", stl, `{"render_mode":"realistic","quality":"standard"}`)
		assertRenderRefusedBeforeAnySideEffect(t, rec, repo, store, q, errcode.OptsNotApplicable)
	})
	for _, tc := range []struct {
		name, source, fixture, opts string
	}{
		{"brushed steel", "stl", "public/nasa-hubble-all-pieces.stl", `{"finish":"brushed"}`},
		{"blasted plate", "iges", "synthetic/surfaces_only.iges", `{"finish":"sandblasted","render_mode":"technical"}`},
		{"mixed metal finishes", "step", "synthetic/units_inch.step", `{"finish":"sandblasted","body_surfaces":[{"body":0,"material":"aluminum","finish":"brushed"}]}`},
		{"STEP body finishes", "step", "synthetic/units_inch.step", `{"body_surfaces":[{"body":0,"material":"copper","finish":"polished"}]}`},
		{"IGES body color", "iges", "synthetic/surfaces_only.iges", `{"body_surfaces":[{"body":0,"color":"blue"}]}`},
		{"STEP surface colors", "step", "synthetic/units_inch.step", `{"color":"source","view":"auto"}`},
		{"automatic STEP camera", "step", "synthetic/units_inch.step", `{"view":"auto"}`},
		{"automatic STL camera", "stl", "public/nasa-hubble-all-pieces.stl", `{"view":"auto","render_mode":"realistic","dimensions":false}`},
		{"automatic IGES camera", "iges", "synthetic/surfaces_only.iges", `{"view":"auto","background":"transparent"}`},
		{"all STEP options", "step", "synthetic/units_inch.step", `{"view":"top","size":512,"quality":"fine","background":"transparent","assume_unit":"cm","dimensions":false,"render_mode":"technical","material":"copper","color":"blue","finish":"polished"}`},
		{"progressive STEP", "step", "synthetic/units_inch.step", `{"progressive":true}`},
		{"progressive realistic IGES", "iges", "synthetic/surfaces_only.iges", `{"render_mode":"realistic","progressive":true}`},
		{"progressive technical STL", "stl", "public/nasa-hubble-all-pieces.stl", `{"render_mode":"technical","progressive":true}`},
		{"IGES realistic", "iges", "synthetic/surfaces_only.iges", `{"render_mode":"realistic"}`},
		{"STL technical", "stl", "public/nasa-hubble-all-pieces.stl", `{"render_mode":"technical"}`},
		{"IGES material", "iges", "synthetic/surfaces_only.iges", `{"material":"aluminum"}`},
		{"STL color and finish", "stl", "public/nasa-hubble-all-pieces.stl", `{"color":"black","finish":"anodized"}`},
		{"no options", "step", "synthetic/units_inch.step", `{}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo, store, q := &fakeRepo{}, &fakeStorage{}, &fakeQueue{}
			srv, _ := newTestServer(repo, store, q)
			srv.SetCapabilityCatalog(&fakeCatalog{found: true, match: match})
			rec := postCADRenderOnServer(t, srv, "in."+tc.source, readCADFixture(t, tc.fixture), tc.opts)
			if rec.Code != http.StatusAccepted {
				t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
			}
			if repo.created == nil || repo.created.CapabilityID != "octoconv.render.cad" || repo.created.CapabilityVersion != 3 ||
				repo.created.DispatchOwner != "protocol" || q.enqueueCalls != 0 {
				t.Fatalf("expected a job pinned to the v3 model render worker, got %+v", repo.created)
			}
			var want map[string]any
			if err := json.Unmarshal([]byte(tc.opts), &want); err != nil {
				t.Fatal(err)
			}
			var echo struct {
				Opts map[string]any `json:"opts"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &echo); err != nil {
				t.Fatal(err)
			}
			if !maps.EqualFunc(repo.created.Opts, want, reflect.DeepEqual) || !maps.EqualFunc(echo.Opts, want, reflect.DeepEqual) {
				t.Fatalf("stored %+v, echoed %+v, want %+v", repo.created.Opts, echo.Opts, want)
			}
			if len(want) == 0 && echo.Opts != nil {
				t.Fatal("empty opts must be omitted from the response")
			}
		})
	}
}

func TestCADAutomaticViewCannotBeAdvertisedAsV2(t *testing.T) {
	if cadProtocolJob(convert.EngineCAD, convert.OperationRender, "octoconv.render.cad", 2, map[string]any{"view": "auto"}) {
		t.Fatal("auto admitted on a legacy model worker")
	}
	if !cadProtocolJob(convert.EngineCAD, convert.OperationRender, "octoconv.render.cad", 2, map[string]any{"view": "iso"}) {
		t.Fatal("existing v2 parameters stopped working")
	}
}

func TestCADSourceColorsRequireV3(t *testing.T) {
	if cadProtocolJob(convert.EngineCAD, convert.OperationRender, "octoconv.render.cad", 2, map[string]any{"color": "source"}) {
		t.Fatal("source color admitted on a legacy model worker")
	}
}

func TestCADBodySurfacesRequireV3(t *testing.T) {
	opts := map[string]any{"body_surfaces": []any{map[string]any{"body": 0, "material": "steel"}}}
	if cadProtocolJob(convert.EngineCAD, convert.OperationRender, "octoconv.render.cad", 2, opts) {
		t.Fatal("body surfaces admitted on a legacy model worker")
	}
}

func TestCADMetalFinishesRequireManifestSupport(t *testing.T) {
	for _, finish := range []string{"brushed", "sandblasted"} {
		t.Run(finish, func(t *testing.T) {
			if cadProtocolJob(convert.EngineCAD, convert.OperationRender, "octoconv.render.cad", 2, map[string]any{"finish": finish}) {
				t.Fatal("legacy worker admitted a new finish")
			}
			repo, store, q := &fakeRepo{}, &fakeStorage{}, &fakeQueue{}
			srv, _ := newTestServer(repo, store, q)
			match := cadMatch("octoconv.render.cad", convert.OperationRender)
			match.CapabilityVersion = 3
			match.ParameterSchema = []byte(`{"type":"object","properties":{"finish":{"type":"string","enum":["bare","polished","anodized","matte_powder_coat"]}},"additionalProperties":false}`)
			srv.SetCapabilityCatalog(&fakeCatalog{found: true, match: match})
			rec := postCADRenderOnServer(t, srv, "in.step", readCADFixture(t, "synthetic/units_inch.step"), `{"finish":"`+finish+`"}`)
			assertRenderRefusedBeforeAnySideEffect(t, rec, repo, store, q, errcode.InvalidOptions)
		})
	}
}
