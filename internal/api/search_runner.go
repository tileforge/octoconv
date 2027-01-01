package api

import (
	"context"
	"time"

	"github.com/google/uuid"
	"github.com/tileforge/octoconv/internal/search"
)

type searchRunner struct {
	index       *search.Client
	store       automationStore
	enabled     func(context.Context, uuid.UUID) (bool, error)
	interrupted func()
	wake        chan uuid.UUID
	removed     chan searchRemoval
}

type searchRemoval struct {
	owner uuid.UUID
	file  search.Ref
}

func (s *Server) StartLibrarySearch(ctx context.Context, index *search.Client, enabled func(context.Context, uuid.UUID) (bool, error), interrupted func()) <-chan struct{} {
	done := make(chan struct{})
	store, ok := s.storage.(automationStore)
	if !ok || enabled == nil || index == nil {
		close(done)
		return done
	}
	a := &searchRunner{index: index, store: store, enabled: enabled, interrupted: interrupted,
		wake: make(chan uuid.UUID, 128), removed: make(chan searchRemoval, 128)}
	s.search = a
	go func() {
		defer close(done)
		scanned := make(chan struct{})
		go func() {
			defer close(scanned)
			sweepLibraries(ctx, store, a.wake, 30*time.Second, "search")
		}()
		s.runSearch(ctx)
		<-scanned
	}()
	return done
}

// Requests never wait for indexing. A full queue is repaired at the next sweep.
func (s *Server) notifySearch(owner uuid.UUID) {
	if s.search != nil {
		select {
		case s.search.wake <- owner:
		default:
		}
	}
}

func (s *Server) forgetSearch(owner uuid.UUID, id, version string) {
	if s.search != nil {
		select {
		case s.search.removed <- searchRemoval{owner, search.Ref{ID: id, Version: version}}:
		default:
			s.notifySearch(owner)
		}
	}
}

func (s *Server) runSearch(ctx context.Context) {
	a := s.search
	pending := make(searchRetries)
	ticker := time.NewTicker(200 * time.Millisecond)
	defer ticker.Stop()
	for ctx.Err() == nil {
		select {
		case <-ctx.Done():
			return
		case removed := <-a.removed:
			_ = a.index.Forget(ctx, removed.owner, removed.file)
			s.notifySearch(removed.owner)
		case now := <-ticker.C:
			pending.wakeDue(now, a.wake)
		case owner := <-a.wake:
			more, delay := s.dispatchSearch(ctx, owner)
			if more {
				s.notifySearch(owner)
			}
			if delay > 0 {
				pending.schedule(owner, time.Now().Add(time.Duration(delay)*time.Second))
			}
		}
	}
}
