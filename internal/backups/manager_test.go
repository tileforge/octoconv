package backups

import (
	"encoding/json"
	"github.com/google/uuid"
	"net"
	"testing"
	"time"
)

func TestBackupManager(t *testing.T) {
	m := new(Manager)
	if _, err := m.Start(Command{Action: "create"}); err != ErrOffline {
		t.Fatal(err)
	}
	a, b := net.Pipe()
	defer b.Close()
	go m.serve(t.Context(), a)
	b.SetDeadline(time.Now().Add(5 * time.Second))
	send := json.NewEncoder(b)
	snapshot := Snapshot{Revision: uuid.NewString(), Policy: Policy{At: "03:00", MaxAge: 36}, Count: 1,
		Items: []Archive{{Name: "octoconv-demo-20261201T013000Z-01234567.tar.gz.age", Created: 1700000000, Bytes: 23, Managed: true, Check: "saved"}}}
	if err := send.Encode(snapshot); err != nil {
		t.Fatal(err)
	}
	for i := 0; !m.Snapshot().Online && i < 100; i++ {
		time.Sleep(10 * time.Millisecond)
	}
	if !m.Snapshot().Online {
		t.Fatal("no snapshot")
	}
	for _, cmd := range []Command{{Action: "verify", Archive: "../secret"}, {Action: "create", Archive: "file"},
		{Action: "restore"}, {Action: "settings", Policy: &Policy{At: "99:00"}}} {
		cmd.Revision = snapshot.Revision
		if _, err := m.Start(cmd); err != ErrInvalid {
			t.Fatalf("invalid request accepted: %v", err)
		}
	}
	if _, err := m.Start(Command{Action: "create", Revision: "old"}); err != ErrBusy {
		t.Fatal("stale command")
	}
	got := make(chan Command, 1)
	go func() { var c Command; _ = json.NewDecoder(b).Decode(&c); got <- c }()
	command := Command{Action: "verify", Revision: snapshot.Revision, Archive: snapshot.Items[0].Name}
	op, err := m.Start(command)
	if err != nil {
		t.Fatal(err)
	}
	if request := <-got; request.ID != op.ID || request.Archive != command.Archive || op.Phase != "queued" {
		t.Fatal("command mismatch")
	}
	if err := send.Encode(snapshot); err != nil {
		t.Fatal(err)
	}
	if _, err = m.Start(command); err != ErrBusy {
		t.Fatal("heartbeat cleared pending operation")
	}
	snapshot.Revision = uuid.NewString()
	op.Phase = "done"
	snapshot.Operation = &op
	if err := send.Encode(snapshot); err != nil {
		t.Fatal(err)
	}
	for i := 0; m.Snapshot().Revision != snapshot.Revision && i < 100; i++ {
		time.Sleep(10 * time.Millisecond)
	}
	if m.Snapshot().Operation.Phase != "done" {
		t.Fatal("did not receive final state")
	}
	b.Close()
	for i := 0; m.Snapshot().Online && i < 100; i++ {
		time.Sleep(10 * time.Millisecond)
	}
	if m.Snapshot().Online {
		t.Fatal("disconnect not detected")
	}
}
