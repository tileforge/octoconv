package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/tileforge/octoconv/internal/workerproto"
)

func TestAdminArguments(t *testing.T) {
	for _, line := range []string{
		"", "list cad", "list --json --json", "status", "status --json", "status --json archive",
		"enable", "disable --all", "drain archive extra", "revoke archive", "revoke --confirm",
		"revoke --confirm archive", "revoke archive --force", "disable archive --confirm", "remove archive",
	} {
		if _, err := parseAdmin(strings.Fields(line)); err == nil {
			t.Errorf("accepted %q", line)
		}
	}
	for _, line := range []string{"list", "list --json", "status archive", "status archive --json", "disable archive", "enable archive", "drain archive", "revoke archive --confirm"} {
		args := strings.Fields(line)
		cmd, err := parseAdmin(args)
		if err != nil || cmd.action != args[0] || cmd.json != strings.HasSuffix(line, "--json") || (cmd.action != "list" && cmd.target != "archive") {
			t.Errorf("%s: %+v, %v", line, cmd, err)
		}
	}
}

func TestAdminTarget(t *testing.T) {
	root, owner, now := installation(t)
	if err := owner.provision(root, catalog[:1], now, true); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"cad", "image", "../archive", "ARCHIVE", uuid.Nil.String(), "not-a-worker"} {
		if _, err := adminTarget(filepath.Join(root, "core"), name); err == nil {
			t.Errorf("resolved %q", name)
		}
	}
	core := filepath.Join(root, "core")
	id, err := adminTarget(core, "archive")
	if err != nil || id.String() != string(read(t, core, "archive.id")) {
		t.Fatalf("archive: %v, %v", id, err)
	}
	if got, err := adminTarget(t.TempDir(), id.String()); err != nil || got != id {
		t.Fatalf("external catalog: %v, %v", got, err)
	}
	if err := os.Remove(filepath.Join(core, "manifests", id.String(), "manifest.json")); err != nil {
		t.Fatal(err)
	}
	if _, err := adminTarget(core, "archive"); err == nil {
		t.Fatal("resolved a role without a trusted manifest")
	}
}

func TestWorkerOutput(t *testing.T) {
	beat := time.Date(2026, 12, 21, 12, 0, 0, 0, time.FixedZone("local", 4*3600))
	v := workerproto.WorkerView{
		WorkerID: uuid.NewString(), Dispatch: "disabled",
		Sessions: []workerproto.SessionView{{SessionID: uuid.NewString(), State: "ready", LastHeartbeatAt: &beat, ActiveAttempts: 2}},
	}
	wire, err := json.Marshal(v)
	if err != nil || bytes.Contains(wire, []byte("dispatch")) || bytes.Contains(wire, []byte("Dispatch")) {
		t.Fatalf("unexpected HTTP worker JSON %s (%v)", wire, err)
	}
	var out bytes.Buffer
	r := workerReport{WorkerView: v, Role: "archive", DispatchState: v.Dispatch, Ready: 1, Active: 2}
	if err := printWorkers(&out, []workerReport{r}, true); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"archive", "disabled", "1/1", v.WorkerID, v.Sessions[0].SessionID, "2026-12-21T08:00:00Z"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("missing %s in %s", want, out.String())
		}
	}
}
