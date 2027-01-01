package api

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestSearchRetryPerOwner(t *testing.T) {
	pending := make(searchRetries)
	owner := uuid.New()
	now := time.Now()
	poll := now.Add(searchPoll * time.Second)
	retry := now.Add(searchRetry * time.Second)
	pending.schedule(owner, poll)
	for i := range maxSearchRetries {
		pending.schedule(owner, retry.Add(time.Duration(i)*time.Millisecond))
	}
	if len(pending) != 1 || !pending[owner].Equal(poll) {
		t.Fatal("a slow retry displaced the pending poll")
	}
	for range maxSearchRetries {
		pending.schedule(uuid.New(), retry)
	}
	pending.schedule(owner, now)
	if len(pending) != maxSearchRetries || !pending[owner].Equal(now) {
		t.Fatal("full schedule failed to retain an earlier deadline")
	}
	wake := make(chan uuid.UUID, 1)
	wake <- uuid.Nil
	pending.wakeDue(now, wake)
	<-wake
	pending.wakeDue(now, wake)
	if len(wake) != 1 || <-wake != owner || len(pending) != maxSearchRetries-1 {
		t.Fatal("full wake queue lost or duplicated the due poll")
	}
}

func TestSearchInterruption(t *testing.T) {
	f := newSearchFixture()
	f.s.search.enabled = func(context.Context, uuid.UUID) (bool, error) {
		panic("private detail")
	}
	reports := 0
	f.s.search.interrupted = func() { reports++ }
	more, delay := f.s.dispatchSearch(t.Context(), f.lib.Client)
	if more || delay != searchRetry || reports != 1 {
		t.Fatalf("more=%v delay=%d reports=%d", more, delay, reports)
	}
}
