package library

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"
)

type indexStub struct {
	Store
	data []byte
}

func (s *indexStub) ReadLibraryIndex(context.Context, uuid.UUID) ([]byte, string, error) {
	return s.data, "etag", nil
}
func (s *indexStub) WriteLibraryIndex(_ context.Context, _ uuid.UUID, data []byte, _ string) (bool, error) {
	s.data = data
	return true, nil
}

func TestAutomationJournalCapacity(t *testing.T) {
	c := catalog{Rules: []Rule{{ID: "r", Event: Result, Source: "png", FolderID: "a", Enabled: true}}}
	e := Entry{Kind: Result, FolderID: "a", Format: "png"}
	if c.emit(e, Upload) {
		t.Fatal("wrong event")
	}
	wrong := e
	wrong.FolderID = "b"
	if c.emit(wrong, Result) {
		t.Fatal("wrong folder")
	}
	wrong = e
	wrong.Format = "pdf"
	if c.emit(wrong, Result) {
		t.Fatal("wrong type")
	}
	for n := range maxQueued + historyLimit + 10 {
		e.ID = fmt.Sprint(n)
		if !c.emit(e, Result) {
			t.Fatal("event not matched")
		}
	}
	if len(c.Runs) != maxQueued+historyLimit || c.Runs[0].FileID != "0" || c.Runs[maxQueued].FileID != fmt.Sprint(maxQueued+10) ||
		c.Runs[maxQueued].Reason != "queue_full" {
		t.Fatal("incorrect eviction or overflow handling")
	}
	for _, run := range c.Runs[:maxQueued] {
		if run.State != Queued {
			t.Fatal("evicted a pending run")
		}
	}
}

func TestAutomationInterruptedSubmissionIsNotReplayed(t *testing.T) {
	past := time.Now().Add(-10 * time.Minute)
	recent := time.Now()
	c := catalog{Schema: 2, Entries: map[string]Entry{}, Pending: map[string]time.Time{}, Runs: []Run{
		{ID: "old", State: Starting, Started: &past}, {ID: "new", State: Starting, Started: &recent},
	}}
	data, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	l := Library{Store: &indexStub{data: data}, Client: uuid.New()}
	if _, ok, err := l.Claim(t.Context()); ok || err != nil {
		t.Fatalf("unexpected claim: %v", err)
	}
	status, err := l.Automation(t.Context())
	if err != nil || status.Runs[0].State != Starting || status.Runs[1].State != Unknown {
		t.Fatalf("unexpected recovery: %+v, %v", status, err)
	}
}
