package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/tileforge/octoconv/internal/accounts"
	"github.com/tileforge/octoconv/internal/library"
	"github.com/tileforge/octoconv/internal/workflow"
)

type ruleStore struct{ *libraryStoreFake }

func (s ruleStore) WalkLibraries(ctx context.Context, visit func(uuid.UUID) bool) error {
	for id := range s.indexes {
		if !visit(id) {
			break
		}
	}
	return ctx.Err()
}

type ruleFlows struct {
	Workflows
	granted  bool
	admitted workflow.AdmitInput
}

func (f *ruleFlows) Granted(context.Context, uuid.UUID, map[string]time.Duration, bool) ([]workflow.GrantedDefinition, error) {
	if !f.granted {
		return nil, nil
	}
	return []workflow.GrantedDefinition{{Name: "web", Version: 2, BudgetSeconds: 50, Available: true,
		Steps: []workflow.Transition{{Source: "png", Target: "jpg"}, {Source: "jpg", Target: "pdf"}}}}, nil
}
func (f *ruleFlows) FirstEngine(context.Context, workflow.AdmitInput) (string, error) {
	return "image", nil
}
func (f *ruleFlows) Admit(_ context.Context, in workflow.AdmitInput) (uuid.UUID, error) {
	f.admitted = in
	return in.JobID, nil
}

func TestAutomationAPI(t *testing.T) {
	store := ruleStore{libraryFake()}
	repo := &repeatRepoFake{}
	srv, resolver := newTestServer(repo, store, &fakeQueue{})
	srv.SetCapabilityCatalog(imageCatalog())
	id := resolver.client.ID
	active := true
	srv.automation = &automationRunner{store: store, enabled: func(_ context.Context, who uuid.UUID) (bool, error) { return who == id && active, nil }, wake: make(chan uuid.UUID, 8)}
	flows := &ruleFlows{granted: true}
	srv.SetWorkflows(flows)
	router := srv.Routes()
	viewer := false
	request := func(method, path string, body any, want int) []byte {
		t.Helper()
		data, ok := body.([]byte)
		if !ok && body != nil {
			data, _ = json.Marshal(body)
		}
		req := authed(httptest.NewRequest(method, "/v1/library/"+path, bytes.NewReader(data)))
		if viewer {
			req = req.WithContext(context.WithValue(req.Context(), workspaceKey{}, accounts.Session{User: accounts.User{Role: accounts.Viewer}}))
		}
		if ok {
			req.Header.Set("Content-Type", "application/octet-stream")
			req.Header.Set("X-Octoconv-Filename", "figure.PNG")
		}
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != want {
			t.Fatalf("%s %s returned %d, want %d: %.140s", method, path, rec.Code, want, rec.Body.String())
		}
		return rec.Body.Bytes()
	}
	list := func() library.Automation {
		t.Helper()
		var result library.Automation
		if err := json.Unmarshal(request("GET", "rules", nil, 200), &result); err != nil {
			t.Fatal(err)
		}
		return result
	}
	upload := func() { request("POST", "upload", pngBytesFixture(), 201) }
	dispatch := func() library.Run {
		t.Helper()
		select {
		case client := <-srv.automation.wake:
			if client != id || !srv.dispatchAutomation(t.Context(), client) {
				t.Fatal("expected a pending event for the owner")
			}
		default:
			t.Fatal("missing wakeup")
		}
		if srv.dispatchAutomation(t.Context(), id) {
			t.Fatal("a duplicate event was dispatched")
		}
		return list().Runs[0]
	}
	rule := map[string]any{"name": "WebP", "folder_id": "", "source": "PNG", "event": "upload", "operation": "convert", "target": "webp", "workflow": "", "enabled": true}
	upload()
	request("POST", "rules", rule, 201)
	request("POST", "rules", rule, 409)
	first := list()
	if len(first.Rules) != 1 || len(first.Runs) != 0 || len(srv.automation.wake) != 0 {
		t.Fatal("rule applied to existing files")
	}
	original := first.Rules[0]
	viewer = true
	request("GET", "rules", nil, 404)
	request("POST", "rules", rule, 404)
	viewer = false
	resolver.client.ID = uuid.New()
	if len(list().Rules) != 0 {
		t.Fatal("foreign rules disclosed")
	}
	request("DELETE", "rules/"+original.ID+"?version="+original.Version, nil, 404)
	resolver.client.ID = id
	store.conflict = true
	upload()
	if repo.created != nil {
		t.Fatal("admission blocked the library request")
	}
	result := dispatch()
	if result.State != library.Submitted || result.JobID == "" || repo.created == nil || repo.created.ClientID != id ||
		repo.created.SourceFormat != "png" || repo.created.TargetFormat != "webp" || repo.created.CallbackURL != "" {
		t.Fatalf("submission %+v", result)
	}
	active = false
	upload()
	if got := dispatch(); got.State != library.Skipped || got.Reason != "disabled" {
		t.Fatalf("suspended client: %+v", got)
	}
	active = true
	rule["version"] = original.Version
	rule["enabled"] = false
	request("PUT", "rules/"+original.ID, rule, 200)
	request("PUT", "rules/"+original.ID, rule, 409)
	upload()
	if len(srv.automation.wake) != 0 {
		t.Fatal("disabled rule fired")
	}
	request("DELETE", "rules/"+original.ID+"?version="+list().Rules[0].Version, nil, 204)
	delete(rule, "version")
	rule["enabled"] = true
	rule["workflow"] = "web@1"
	rule["operation"] = ""
	rule["target"] = "pdf"
	request("POST", "rules", rule, 422)
	rule["workflow"] = "web@2"
	request("POST", "rules", rule, 201)
	upload()
	if run := dispatch(); run.State != library.Submitted || flows.admitted.Version != 2 || flows.admitted.Name != "web" ||
		flows.admitted.ClientID != id || flows.admitted.Deadline.Before(time.Now().Add(50*time.Second)) || flows.admitted.File == nil ||
		!strings.HasPrefix(flows.admitted.File.ObjectKey, "uploads/") {
		t.Fatalf("workflow: %+v %+v", run, flows.admitted)
	}
	upload()
	flows.granted = false
	if run := dispatch(); run.State != library.Rejected || run.Reason != "action_unavailable" {
		t.Fatalf("revoked grant: %+v", run)
	}
}

func TestAutomationMoveAndRecovery(t *testing.T) {
	ctx := t.Context()
	store := libraryFake()
	l := library.Library{Store: store, Client: uuid.New()}
	folder, err := l.CreateFolder(ctx, "Входящие")
	if err != nil {
		t.Fatal(err)
	}
	rule, err := l.SaveRule(ctx, library.Rule{Name: "Images", Event: library.Moved, FolderID: folder.ID, Source: "png", Target: "webp", Operation: "convert", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := l.Delete(ctx, folder.ID, folder.Version); err != library.ErrFolderUsed {
		t.Fatalf("folder still in use: %v", err)
	}
	file, err := l.Add(ctx, library.Entry{Name: "A.png", Kind: library.Result, Size: 1, Format: "png"}, func(key string) error {
		store.dataByKey[key] = []byte{0}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	update := func(dest string, matched bool) {
		t.Helper()
		file, err = l.Update(ctx, file.ID, file.Version, "B.png", dest, !file.Favorite)
		if err != nil || file.Matched != matched {
			t.Fatalf("move %+v: %v", file, err)
		}
	}
	update("", false)
	update(folder.ID, true)
	update(folder.ID, false)
	// A new process can claim a committed event without the original notification.
	replica := library.Library{Store: store, Client: l.Client}
	run, ok, err := replica.Claim(ctx)
	if err != nil || !ok || run.FileID != file.ID {
		t.Fatalf("%+v %v", run, err)
	}
	if _, ok, err := l.Claim(ctx); ok || err != nil {
		t.Fatal("dispatched twice")
	}
	if err := replica.Finish(ctx, run.ID, library.Submitted, "", uuid.NewString()); err != nil {
		t.Fatal(err)
	}
	update("", false)
	update(folder.ID, true)
	if err := l.DeleteRule(ctx, rule.ID, rule.Version); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := replica.Claim(ctx); ok || err != nil {
		t.Fatal("disabled execution")
	}
	status, err := l.Automation(ctx)
	if err != nil || len(status.Runs) != 2 || status.Runs[0].State != library.Skipped || status.Runs[0].Reason != "rule_changed" {
		t.Fatalf("history %+v: %v", status, err)
	}
}
