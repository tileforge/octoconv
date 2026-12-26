package workerinstall

import (
	"encoding/json"
	"net"
	"testing"
	"time"

	"github.com/google/uuid"
)

func waitFor(t *testing.T, m *Manager, check func(Snapshot) bool) Snapshot {
	t.Helper()
	until := time.Now().Add(3 * time.Second)
	for time.Now().Before(until) {
		snapshot := m.Snapshot()
		if check(snapshot) {
			return snapshot
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatalf("timed out waiting for installer: %+v", m.Snapshot())
	return Snapshot{}
}

func TestSingleOperationAndDisconnect(t *testing.T) {
	m := new(Manager)
	if _, err := m.Start("image", "install", "", uuid.Nil, uuid.Nil); err != ErrOffline {
		t.Fatal(err)
	}
	left, right := net.Pipe()
	defer right.Close()
	go m.serve(t.Context(), left)
	if err := right.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	enc := json.NewEncoder(right)
	dec := json.NewDecoder(right)
	items := []Package{{Profile: "image", Target: "git-aa1e95fbf718", Action: "install", Roles: 1}}
	if err := enc.Encode(update{Packages: items}); err != nil {
		t.Fatal(err)
	}
	snap := waitFor(t, m, func(s Snapshot) bool { return s.Online })
	if _, err := m.Start("image", "update", snap.Revision, uuid.Nil, uuid.Nil); err != ErrStale {
		t.Fatal(err)
	}
	if _, err := m.Start("image", "install", "wrong", uuid.Nil, uuid.Nil); err != ErrStale {
		t.Fatal(err)
	}
	launch := func(action, revision string) Operation {
		t.Helper()
		reply := make(chan Operation, 1)
		go func() {
			var cmd Operation
			if err := dec.Decode(&cmd); err != nil {
				t.Error(err)
			}
			reply <- cmd
		}()
		op, err := m.Start("image", action, revision, uuid.Nil, uuid.Nil)
		if err != nil {
			t.Fatal(err)
		}
		if delivered := <-reply; delivered != op || op.ID == "" || op.Target != items[0].Target {
			t.Fatalf("unexpected command %+v", delivered)
		}
		return op
	}
	op := launch("install", snap.Revision)
	if _, err := m.Start("image", "install", m.Snapshot().Revision, uuid.Nil, uuid.Nil); err != ErrStale {
		t.Fatal(err)
	}
	if err := enc.Encode(update{ID: op.ID, Phase: "building"}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, m, func(s Snapshot) bool { return s.Operation.Phase == "building" })
	items[0].Current = items[0].Target
	items[0].Target = "git-aaaaaaaaaaaa"
	items[0].Action = "update"
	if err := enc.Encode(update{Packages: items, ID: op.ID, Phase: "done"}); err != nil {
		t.Fatal(err)
	}
	fresh := waitFor(t, m, func(s Snapshot) bool { return s.Operation.Phase == "done" })
	if fresh.Revision == snap.Revision {
		t.Fatal("old confirmation still usable")
	}
	launch("update", fresh.Revision)
	right.Close()
	stopped := waitFor(t, m, func(s Snapshot) bool { return !s.Online })
	if stopped.Operation.Phase != "interrupted" || stopped.Packages != nil {
		t.Fatal(stopped)
	}
}

func TestCatalogRejectsMalformedEntries(t *testing.T) {
	p := Package{Profile: "cad", Target: "git-df7a64fa929b", Roles: 4, Action: "current"}
	if !validCatalog([]Package{p}) || validCatalog([]Package{p, p}) {
		t.Fatal("invalid catalog validation")
	}
	for _, bad := range []string{"--build", "../cad", "cad image", "cad;echo"} {
		p.Profile = bad
		if validCatalog([]Package{p}) {
			t.Fatal("accepted invalid profile")
		}
	}
}
