package api

import (
	"bytes"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/tileforge/octoconv/internal/convert"
	"github.com/tileforge/octoconv/internal/inspect"
	"github.com/tileforge/octoconv/internal/workerproto"
)

func TestDiagramAdmission(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, ext, target, raw, opts string
		status                       int
	}{
		{"Mermaid", "MMD", "svg", "flowchart TD\n A --> B", "", 202},
		{"Mermaid alias", "mermaid", "png", "\ufeff%% note\ngraph LR; A-->B", `{"background":"transparent","scale":2}`, 202},
		{"PlantUML", "puml", "png", "@startuml\n A -> B\n@enduml", "", 202},
		{"PlantUML alias", "plantuml", "svg", "@startuml\n A -> B\n@enduml", "", 202},
		{"DOT", "dot", "svg", "// Test\nstrict digraph { a -> b }", "", 202},
		{"DOT alias", "gv", "png", "/* note */ graph {a -- b}", "", 202},
		{"Sankey", "mmd", "svg", "sankey\nA,B,5", "", 202},
		{"Block", "mmd", "svg", "block\nA[\"one\"] B[\"two\"]", "", 202},
		{"Packet", "mmd", "svg", "packet\n0-7: \"one\"", "", 202},
		{"Architecture", "mmd", "svg", "architecture\nservice db(database)[Database]", "", 202},
		{"Radar", "mmd", "svg", "radar\naxis A, B, C\ncurve s{1,2,3}", "", 202},
		{"Treemap", "mmd", "svg", "treemap\n\"Group\"\n    \"A\": 5", "", 202},
		{"ZenUML", "mmd", "svg", "zenuml\nAlice->Bob: Hi", "", 202},
		{"Git with colon", "mermaid", "png", "%% title\ngitGraph:\n commit", "", 202},
		{"Beta block", "mmd", "svg", "block-beta\nA", "", 202},
		{"DOT quoted", "gv", "png", "digraph\"G\"{a -> b}", "", 202},
		{"DOT HTML ID", "dot", "svg", "digraph<G>{a -> b}", "", 202},
		{"DOT line comment", "dot", "svg", "graph// title\nG{a--b}", "", 202},
		{"DOT block comment", "dot", "svg", "digraph/* note */G{a -> b}", "", 202},
		{"DOT strict comment", "dot", "svg", "strict/*x*/digraph G{a->b}", "", 202},
		{"DOT invalid prefix", "dot", "svg", "graphical notes", "", 422},
		{"DOT invalid suffix", "dot", "svg", "graph/bad", "", 422},
		{"Mermaid invalid prefix", "mmd", "svg", "blocker\ntext", "", 422},
		{"binary", "mmd", "png", "graph TD;\x00x", "", 422},
		{"wrong type", "dot", "svg", "@startuml\nA -> B\n@enduml", "", 422},
		{"invalid options", "dot", "svg", "digraph G { a -> b }", `{"scale":2}`, 422},
		{"not active", "dot", "svg", "graph {a -- b}", "", 422},
		{"unrelated worker", "dot", "png", "graph {a -- b}", "", 422},
		{"too large", "puml", "png", string(make([]byte, workerproto.MaxDiagramBytes+1)), "", 413},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo, store, q := &fakeRepo{}, &fakeStorage{}, &fakeQueue{}
			srv, _ := newTestServer(repo, store, q)
			m := workerproto.Match{CapabilityID: workerproto.DiagramCapability, CapabilityVersion: 1, ClientOperation: "diagram", LegacyOperation: "diagram", LegacyEngine: convert.EngineDocument, ParameterSchema: []byte("{}")}
			if tc.name == "unrelated worker" {
				m.CapabilityID = workerproto.TabularCapability
			}
			srv.SetCapabilityCatalog(&fakeCatalog{match: m, found: tc.name != "not active"})
			body, ct := multipartFields(t, "file."+tc.ext, []byte(tc.raw), map[string]string{"operation": "diagram", "target": tc.target, "opts": tc.opts})
			req := authed(httptest.NewRequest("POST", "/v1/jobs", body))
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
			src := convert.NormalizeFormat(tc.ext)
			j := repo.created
			if j == nil || j.CapabilityID != m.CapabilityID || j.Operation != "diagram" || j.DispatchOwner != "protocol" || j.Inputs[0].Format != src {
				t.Fatalf("incorrect owner or format: %+v", j)
			}
			tr := inspect.NewTracker(inspect.Budget{MaxBytes: 1 << 20, MaxDuration: time.Minute})
			got, _, _ := detectInspectFormat(memMultipartFile{bytes.NewReader([]byte(tc.raw))}, int64(len(tc.raw)), src, tr)
			if got != src {
				t.Fatalf("inspection: %s != %s", got, src)
			}
		})
	}
}
