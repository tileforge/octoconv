package workerproto

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/tileforge/octoconv/internal/convert"
	"github.com/tileforge/octoconv/internal/jobs"
	"github.com/tileforge/octoconv/internal/storage"
)

func claimCADRender(t *testing.T, live liveSession, source string) (uuid.UUID, assignmentWire) {
	t.Helper()
	id := uuid.New()
	capability, err := parseManifest(live.manifest)
	if err != nil {
		t.Fatal(err)
	}
	_, err = jobs.NewRepo(live.pool).Create(t.Context(), jobs.CreateParams{
		ID: id, ClientID: insertClient(t, live.pool), Operation: "render", Engine: "cad",
		SourceFormat: source, TargetFormat: "png", DispatchOwner: "protocol", ProtocolAttemptBudget: time.Minute,
		CapabilityID: capability.id, CapabilityVersion: capability.version,
		Input: jobs.Input{Format: source, ObjectKey: storage.InputKey(id, 0, "in."+source), SizeBytes: 4},
	})
	if err != nil {
		t.Fatal(err)
	}
	status, body := pullOnce(t, live, 1)
	var pull pullWire
	if status != http.StatusOK || json.Unmarshal(body, &pull) != nil || len(pull.Assignments) != 1 || pull.Assignments[0].JobID != id.String() {
		t.Fatalf("pull status %d, want one assignment for %s", status, id)
	}
	return id, pull.Assignments[0]
}

func TestCADRenderClaimPresignsMeasurements(t *testing.T) {
	ln := startWorkerListener(t)
	live := ln.hello(t, readPositiveFixture(t, "manifest-cad-render.json"))
	_, a := claimCADRender(t, live, "step")
	if scope, ok := a.Extensions["cad_step_cache_scope"].(string); !ok || len(scope) != 64 {
		t.Fatal("missing STEP cache scope")
	}
	if len(a.Outputs) != 2 || a.Outputs[0].Role != "primary" || a.Outputs[0].Format != "png" {
		t.Fatalf("outputs = %+v", a.Outputs)
	}
	want := fileLinkURL("PUT", storage.AttemptOutputKey(uuid.MustParse(a.AttemptID), 1))
	m := a.Outputs[1]
	if m.Role != "measurements" || m.Format != "json" || m.Ordinal != 1 || m.Href != want || m.ExpiresAt == "" || m.ExpiresAt != a.Outputs[0].ExpiresAt {
		t.Fatalf("measurements link = %+v", m)
	}
}

func TestCADRenderAllowsPNGOnly(t *testing.T) {
	var model manifestDoc
	if err := json.Unmarshal(readPositiveFixture(t, "manifest-cad-render.json"), &model); err != nil {
		t.Fatal(err)
	}
	v1, v2, noPort := model.Capabilities[0], model.Capabilities[0], model.Capabilities[0]
	v1.Version = "1"
	v2.Version = "2"
	v2.ParameterSchema = json.RawMessage(`{"type":"object","properties":{"view":{"enum":["iso"]}}}`)
	noPort.Outputs = noPort.Outputs[:1]
	for _, tc := range []struct {
		name     string
		source   string
		manifest []byte
		links    int
	}{
		{"model v2", "stl", mustJSON(t, map[string]any{"capabilities": []capabilityDoc{v2}}), 2},
		{"model v3", "stl", readPositiveFixture(t, "manifest-cad-render.json"), 2},
		{"model v1", "step", mustJSON(t, map[string]any{"capabilities": []capabilityDoc{v1}}), 1},
		{"model without measurements port", "iges", mustJSON(t, map[string]any{"capabilities": []capabilityDoc{noPort}}), 1},
		{"drawing", "dxf", readPositiveFixture(t, "manifest-caddraw-render.json"), 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ln := startWorkerListener(t)
			live := ln.hello(t, tc.manifest)
			id, a := claimCADRender(t, live, tc.source)
			if len(a.Outputs) != tc.links || a.Outputs[0].Role != "primary" {
				t.Fatalf("outputs = %+v", a.Outputs)
			}
			primary := stageCADArtifact(live, a, "primary", 0, "png", []byte("render"))
			url := attemptPaths(live.addr, uuid.MustParse(a.AttemptID))[3]
			status, _, body := postAttempt(t, live, url, a.AttemptToken, completeArtifacts(t, primary))
			if status != http.StatusOK || outputCount(t, live.pool, id) != 1 {
				t.Fatalf("PNG-only complete status %d: %s", status, body)
			}
		})
	}
}

const stepMeasurements = `{"schema":"octoconv.measurements/v1","format":"step","unit":"mm","unit_source":"declared",
	"bbox":{"min":[0,0,0],"max":[10,20,30]},"solids":1,"closed_solids":1,"volume":4500,"area":2000,
	"billet_volume":6000,"material_utilization":0.75}`

func stageCADArtifact(live liveSession, a assignmentWire, role string, ordinal int, format string, data []byte) map[string]any {
	live.store.put(storage.AttemptOutputKey(uuid.MustParse(a.AttemptID), ordinal), data)
	art := primaryArtifact(format, convert.MIMEType(format), fmt.Sprintf("%x", sha256.Sum256(data)), ordinal, len(data))
	art["role"] = role
	return art
}

func TestCADRenderCompletePublishesMeasurements(t *testing.T) {
	ln := startWorkerListener(t)
	live := ln.hello(t, readPositiveFixture(t, "manifest-cad-render.json"))
	id, a := claimCADRender(t, live, "step")
	progressURL := attemptPaths(live.addr, uuid.MustParse(a.AttemptID))[1]
	for i, stage := range []string{"guard", "mesh", "render", "judge"} {
		raw := []byte(fmt.Sprintf(`{"protocol_version":2,"percent":null,"stage":%q,"stage_index":%d,"stage_count":4}`, stage, i+1))
		status, _, body := postAttempt(t, live, progressURL, a.AttemptToken, raw)
		if status != http.StatusOK {
			t.Fatalf("progress %d: %s", status, body)
		}
		assertCADStage(t, live, id, stage, i+1)
	}
	primary := stageCADArtifact(live, a, "primary", 0, "png", []byte("render"))
	doc := stageCADArtifact(live, a, "measurements", 1, "json", []byte(stepMeasurements))
	url := attemptPaths(live.addr, uuid.MustParse(a.AttemptID))[3]
	status, _, resp := postAttempt(t, live, url, a.AttemptToken, completeArtifacts(t, doc, primary))
	if status != http.StatusOK {
		t.Fatalf("complete status %d: %s", status, resp)
	}
	assertCADStage(t, live, id, "judge", 4)
	outputs, err := jobs.NewRepo(live.pool).Outputs(t.Context(), id)
	if err != nil || len(outputs) != 2 || outputs[0].Role != "primary" || outputs[0].Filename != "out.png" {
		t.Fatalf("outputs = %+v, error = %v", outputs, err)
	}
	m := outputs[1]
	if m.Ordinal != 1 || m.Role != "measurements" || m.Filename != "measurements.json" || m.Format != "json" || m.ContentType != "application/json" {
		t.Fatalf("measurements output = %+v", m)
	}
	if got, ok := live.store.get(m.ObjectKey); !ok || !bytes.Equal(got, []byte(stepMeasurements)) {
		t.Fatalf("published measurements = %s", got)
	}
}

func TestCADRenderCompleteUsesAssignedOutputsAfterManifestChange(t *testing.T) {
	full := readPositiveFixture(t, "manifest-cad-render.json")
	var model manifestDoc
	if err := json.Unmarshal(full, &model); err != nil {
		t.Fatal(err)
	}
	model.Capabilities[0].Outputs = model.Capabilities[0].Outputs[:1]
	pngOnly := mustJSON(t, map[string]any{"capabilities": model.Capabilities})
	for _, tc := range []struct {
		name                    string
		before, after           []byte
		wantStatus, wantOutputs int
	}{
		{"removed port", full, pngOnly, http.StatusOK, 2},
		{"added port", pngOnly, full, http.StatusConflict, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ln := startWorkerListener(t)
			live := ln.hello(t, tc.before)
			id, a := claimCADRender(t, live, "step")
			if err := ln.repo.Approve(t.Context(), live.workerID, tc.after); err != nil {
				t.Fatal(err)
			}
			primary := stageCADArtifact(live, a, "primary", 0, "png", []byte("render"))
			doc := stageCADArtifact(live, a, "measurements", 1, "json", []byte(stepMeasurements))
			url := attemptPaths(live.addr, uuid.MustParse(a.AttemptID))[3]
			status, _, body := postAttempt(t, live, url, a.AttemptToken, completeArtifacts(t, primary, doc))
			if status != tc.wantStatus || outputCount(t, live.pool, id) != tc.wantOutputs {
				t.Fatalf("complete status %d, want %d: %s", status, tc.wantStatus, body)
			}
		})
	}
}

func TestCADRenderCompleteAllowsNullVolumeAndArea(t *testing.T) {
	ln := startWorkerListener(t)
	live := ln.hello(t, readPositiveFixture(t, "manifest-cad-render.json"))
	id, a := claimCADRender(t, live, "stl")
	openMesh := []byte(`{"schema":"octoconv.measurements/v1","format":"stl","unit":"unspecified","unit_source":"none",
		"bbox":{"min":[0,0,0],"max":[10,20,30]},"volume":null,"volume_null_reason":"stl_not_watertight",
		"area":null,"area_null_reason":"stl_not_watertight"}`)
	primary := stageCADArtifact(live, a, "primary", 0, "png", []byte("render"))
	doc := stageCADArtifact(live, a, "measurements", 1, "json", openMesh)
	url := attemptPaths(live.addr, uuid.MustParse(a.AttemptID))[3]
	status, _, body := postAttempt(t, live, url, a.AttemptToken, completeArtifacts(t, primary, doc))
	if status != http.StatusOK || outputCount(t, live.pool, id) != 2 {
		t.Fatalf("open mesh complete status %d: %s", status, body)
	}
}

func TestCADRenderCompleteRejectsInvalidMeasurements(t *testing.T) {
	for _, tc := range []struct {
		name     string
		doc      string
		oversize bool
	}{
		{name: "inconsistent stock", doc: strings.Replace(stepMeasurements, "0.75", "0.6", 1)},
		{name: "different source", doc: strings.Replace(stepMeasurements, "step", "iges", 1)},
		{name: "format alias", doc: strings.Replace(stepMeasurements, `"format":`, `"format":"iges","Format":`, 1)},
		{name: "optional alias", doc: strings.Replace(stepMeasurements, `"billet_volume":`, `"Billet_volume":`, 1)},
		{name: "escaped duplicate", doc: strings.Replace(stepMeasurements, `"volume":`, `"\u0076olume":0,"volume":`, 1)},
		{name: "duplicate coordinate array", doc: strings.Replace(stepMeasurements, `"max":`, `"max":[],"max":`, 1)},
		{name: "null coordinate", doc: strings.Replace(stepMeasurements, `[0,0,0]`, `[null,0,0]`, 1)},
		{name: "null volume reason", doc: strings.Replace(stepMeasurements, `"volume":`, `"volume_null_reason":null,"volume":`, 1)},
		{name: "null body coordinate", doc: strings.Replace(stepMeasurements, `"solids":`, `"bodies":[{"bbox":{"min":[0,null,0],"max":[10,20,30]}}],"solids":`, 1)},
		{name: "body alias", doc: strings.Replace(stepMeasurements, `"solids":`, `"bodies":[{"BBox":{"min":[0,0,0],"max":[10,20,30]}}],"solids":`, 1)},
		{name: "oversized declaration", doc: stepMeasurements, oversize: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ln := startWorkerListener(t)
			live := ln.hello(t, readPositiveFixture(t, "manifest-cad-render.json"))
			id, a := claimCADRender(t, live, "step")
			attemptID := uuid.MustParse(a.AttemptID)
			primary := stageCADArtifact(live, a, "primary", 0, "png", []byte("render"))
			doc := stageCADArtifact(live, a, "measurements", 1, "json", []byte(tc.doc))
			if tc.oversize {
				doc["byte_size"] = (4 << 20) + 1
			}
			status, hdr, resp := postAttempt(t, live, attemptPaths(live.addr, attemptID)[3], a.AttemptToken, completeArtifacts(t, primary, doc))
			assertProtocolError(t, status, hdr, resp, http.StatusConflict, "artifact_rejected")
			if outputCount(t, live.pool, id) != 0 || jobStatusOf(t, live.pool, id) != jobs.StatusActive {
				t.Fatal("invalid measurements published a result")
			}
			if tc.oversize && live.store.copyCount() != 0 {
				t.Fatal("copied an oversized declaration")
			}
			for i, art := range []map[string]any{primary, doc} {
				key := storage.AcceptedOutputKey(id, attemptID, i, art["sha256"].(string))
				if _, exists := live.store.get(key); exists {
					t.Fatalf("rejected output %d remained in storage", i)
				}
			}
		})
	}
}

// A rollback can change the schema even when the worker ID is unchanged.
func TestCADRenderRollbackProtectsQueuedOptions(t *testing.T) {
	for _, version := range []string{"2", "3"} {
		t.Run("rollback to v"+version, func(t *testing.T) {
			ln := startWorkerListener(t)
			full := readPositiveFixture(t, "manifest-cad-render.json")
			live := ln.hello(t, full)
			id := uuid.New()
			_, err := jobs.NewRepo(live.pool).Create(t.Context(), jobs.CreateParams{
				ID: id, ClientID: insertClient(t, live.pool), Operation: "render", Engine: "cad", SourceFormat: "step", TargetFormat: "png", DispatchOwner: "protocol", ProtocolAttemptBudget: time.Minute,
				CapabilityID: "octoconv.render.cad", CapabilityVersion: 3, Opts: map[string]any{"view": "auto"},
				Input: jobs.Input{Format: "step", ObjectKey: storage.InputKey(id, 0, "in.step"), SizeBytes: 4},
			})
			if err != nil {
				t.Fatal(err)
			}
			var model manifestDoc
			if err := json.Unmarshal(full, &model); err != nil {
				t.Fatal(err)
			}
			model.Capabilities[0].Version = json.Number(version)
			model.Capabilities[0].ParameterSchema = json.RawMessage(`{"type":"object","properties":{"view":{"enum":["iso"]}},"additionalProperties":false}`)
			narrow := mustJSON(t, map[string]any{"capabilities": model.Capabilities})
			if err := ln.repo.Approve(t.Context(), live.workerID, narrow); err != nil {
				t.Fatal(err)
			}
			status, body := pullOnce(t, live, 1)
			var stale pullWire
			if status != http.StatusOK || json.Unmarshal(body, &stale) != nil || len(stale.Assignments) != 0 || !stale.Control.Drain {
				t.Fatalf("old session should drain: status %d, assignments %d", status, len(stale.Assignments))
			}
			live.manifest = narrow
			replacement := helloAgain(t, live)
			status, body = pullOnce(t, replacement, 1)
			var blocked pullWire
			if status != http.StatusOK || json.Unmarshal(body, &blocked) != nil || len(blocked.Assignments) != 0 || holdCount(t, live.pool, id) != 0 {
				t.Fatalf("incompatible claim status %d, assignments %d", status, len(blocked.Assignments))
			}
			if err := ln.repo.Approve(t.Context(), live.workerID, full); err != nil {
				t.Fatal(err)
			}
			live.manifest = full
			status, body = pullOnce(t, helloAgain(t, live), 1)
			var restored pullWire
			if status != http.StatusOK || json.Unmarshal(body, &restored) != nil || len(restored.Assignments) != 1 || restored.Assignments[0].JobID != id.String() {
				t.Fatalf("restored claim status %d, assignments %d", status, len(restored.Assignments))
			}
			var opts map[string]string
			if err := json.Unmarshal(restored.Assignments[0].Parameters, &opts); err != nil || opts["view"] != "auto" {
				t.Fatalf("options changed: %v %v", opts, err)
			}
		})
	}
}

func TestCADRenderRejectsOldBinaryWithNewManifest(t *testing.T) {
	ln := startWorkerListener(t)
	live := ln.hello(t, readPositiveFixture(t, "manifest-cad-render.json"))
	raw := helloBody(live.workerID, manifestDigest(live.manifest), 1)
	status, _, body := doJSON(t, live.client, http.MethodPost, "https://"+live.addr+"/worker/v1/sessions", "", raw, nil)
	if status != http.StatusForbidden || !bytes.Contains(body, []byte("manifest_mismatch")) {
		t.Fatalf("legacy HELLO status %d, want 403 manifest_mismatch", status)
	}
}

func assertCADStage(t *testing.T, live liveSession, id uuid.UUID, stage string, index int) {
	t.Helper()
	job, err := jobs.NewRepo(live.pool).Get(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	if job.Stage == nil || *job.Stage != stage || job.StageIndex == nil || *job.StageIndex != index || job.StageCount == nil || *job.StageCount != 4 {
		t.Fatalf("missing stage %s %d/4 on %s job", stage, index, job.Status)
	}
	if job.ProgressPct != nil || job.EtaSeconds != nil {
		t.Fatalf("%s CAD job must keep percent and ETA null", job.Status)
	}
}
