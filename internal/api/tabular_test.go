package api

import (
	"bytes"
	"github.com/tileforge/octoconv/internal/convert"
	"github.com/tileforge/octoconv/internal/inspect"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/tileforge/octoconv/internal/workerproto"
)

func TestDataOperationAdmission(t *testing.T) {
	t.Parallel()
	table := []byte("Code;Amount\n00123;12\n")
	parquet := []byte("PAR1x\x01\x00\x00\x00PAR1")
	for _, tc := range []struct {
		name, op, input, target, opts string
		data                          []byte
		status                        int
	}{
		{"csv", "tabular", "csv", "parquet", `{"delimiter":"semicolon"}`, table, 202},
		{"json", "tabular", "json", "xlsx", `{}`, []byte(`[{"article":"00123"}]`), 202},
		{"bad json", "tabular", "json", "xlsx", "", table, 422},
		{"bad text", "tabular", "csv", "xlsx", "", []byte("a\x00b\n"), 422},
		{"parquet", "tabular", "parquet", "csv", "", parquet, 202},
		{"truncated", "tabular", "parquet", "csv", "", parquet[:9], 422},
		{"wrong mime", "tabular", "csv", "json", "", pdfBytesFixture(), 422},
		{"wrong option", "tabular", "csv", "json", `{"sheet":"A"}`, table, 422},
		{"missing profile", "tabular", "csv", "xlsx", "", table, 422},
		{"wrong owner", "tabular", "csv", "xlsx", "", table, 422},
		{"pdf", "searchable", "pdf", "pdf", `{"language":"rus+eng"}`, pdfBytesFixture(), 202},
		{"image", "searchable", "png", "pdf", "", pngBytesFixture(), 202},
		{"language", "searchable", "png", "pdf", `{"language":"zzz"}`, pngBytesFixture(), 422},
		{"archive", "searchable", "zip", "pdf", "", bareZipFixture(t), 422},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo, store, q := &fakeRepo{}, &fakeStorage{}, &fakeQueue{}
			srv, _ := newTestServer(repo, store, q)
			id := workerproto.TabularCapability
			if tc.op == "searchable" {
				id = workerproto.SearchableCapability
			}
			if tc.name == "wrong owner" {
				id = "octoconv.convert.document"
			}
			m := workerproto.Match{CapabilityID: id, CapabilityVersion: 1, ClientOperation: tc.op, LegacyOperation: tc.op, LegacyEngine: workerproto.DataEngine(tc.op), ParameterSchema: []byte("{}")}
			srv.SetCapabilityCatalog(&fakeCatalog{match: m, found: tc.name != "missing profile"})
			fields := map[string]string{"operation": tc.op, "target": tc.target, "opts": tc.opts}
			if tc.input == "zip" {
				fields["source"] = "png"
			}
			buf, ct := multipartFields(t, "file."+tc.input, tc.data, fields)
			req := authed(httptest.NewRequest("POST", "/v1/jobs", buf))
			req.Header.Set("Content-Type", ct)
			w := httptest.NewRecorder()
			srv.Routes().ServeHTTP(w, req)
			if w.Code != tc.status {
				t.Fatalf("got %d: %s", w.Code, w.Body)
			}
			if tc.status != 202 {
				assertNoUploadOrEnqueue(t, repo, store, q)
				return
			}
			j := repo.created
			if j == nil || j.CapabilityID != id || j.Operation != tc.op || j.DispatchOwner != "protocol" || j.Inputs[0].Format != tc.input {
				t.Fatalf("unexpected job: %+v", j)
			}
		})
	}
}

func TestTabularInspectionWindows(t *testing.T) {
	t.Parallel()
	raw := make([]byte, convert.SniffWindowBytes+256)
	copy(raw, "PAR1")
	copy(raw[len(raw)-8:], "\x01\x00\x00\x00PAR1")
	for _, tc := range []struct {
		name      string
		extra     int64
		want      string
		exhausted bool
	}{
		{"one byte short", 7, "", true}, {"exact", 8, "parquet", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tr := inspect.NewTracker(inspect.Budget{MaxBytes: convert.SniffWindowBytes + tc.extra, MaxDuration: time.Minute})
			got, _, _ := detectInspectFormat(memMultipartFile{bytes.NewReader(raw)}, int64(len(raw)), "parquet", tr)
			if got != tc.want || tr.Exhausted() != tc.exhausted {
				t.Fatalf("got %q, reason=%v", got, tr.ExhaustedReason())
			}
		})
	}
	header := bytes.Repeat([]byte("a,b,"), convert.SniffWindowBytes/4)
	if !tableText("csv", header, true) || tableText("csv", header, false) {
		t.Fatal("a truncated header is not the entire CSV")
	}
}
