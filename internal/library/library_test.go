package library

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestSearchSnapshot(t *testing.T) {
	ctx := t.Context()
	store := &indexStub{}
	lib := Library{Client: uuid.New(), Store: store}
	c := catalog{Schema: 2, Entries: map[string]Entry{}, Pending: map[string]time.Time{}}
	add := func(kind string) Entry {
		e := Entry{ID: uuid.NewString(), Version: uuid.NewString(), Name: "file", Kind: kind, Size: 1}
		c.Entries[e.ID] = e
		return e
	}
	add(Folder)
	add(Source)
	add(Upload)
	for range PageSize {
		add(Result)
	}
	e := add(Result)
	store.data, _ = json.Marshal(c)
	if files, err := lib.Snapshot(ctx); err != nil || len(files) != PageSize+3 {
		t.Fatalf("incomplete snapshot: %d %v", len(files), err)
	}
	store.data = append(store.data[:len(store.data)-1], []byte(`,"entries":{}}`)...)
	if files, err := lib.Snapshot(ctx); err == nil || files != nil {
		t.Fatal("duplicate entries silently discarded files")
	}
	store.data, _ = json.Marshal(c)
	lib.ReadOnly = true
	if files, err := lib.Snapshot(ctx); err != nil || len(files) != PageSize+1 || files[e.ID] != e {
		t.Fatalf("viewer snapshot: %d %v", len(files), err)
	}
	for _, invalid := range []string{"", uuid.Nil.String(), "stale"} {
		e.Version = invalid
		c.Entries[e.ID] = e
		store.data, _ = json.Marshal(c)
		if files, err := lib.Snapshot(ctx); err == nil || files != nil {
			t.Fatal("accepted invalid file version")
		}
	}
	delete(c.Entries, e.ID)
	for len(c.Entries) <= MaxEntries {
		add(Result)
	}
	store.data, _ = json.Marshal(c)
	if files, err := lib.Snapshot(ctx); err == nil || files != nil {
		t.Fatal("oversized snapshot was truncated")
	}
}
