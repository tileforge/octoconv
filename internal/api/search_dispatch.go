package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"time"

	"github.com/google/uuid"
	"github.com/tileforge/octoconv/internal/library"
	"github.com/tileforge/octoconv/internal/search"
)

const (
	searchTerminal = -1
	searchPoll     = 2
	searchRetry    = 30
)

// Claim at most one item per turn. The private API owns leases, progress
// and retry eligibility. A replica can resume a job started by another.
func (s *Server) dispatchSearch(parent context.Context, owner uuid.UUID) (more bool, delay int) {
	defer func() {
		if recover() != nil {
			if s.search.interrupted != nil {
				s.search.interrupted()
			}
			more, delay = false, searchRetry
		}
	}()
	a := s.search
	ctx, cancel := context.WithTimeout(parent, 2*time.Minute)
	defer cancel()
	enabled, err := a.enabled(ctx, owner)
	if err != nil || !enabled {
		return false, 0
	}
	// Reconciliation must never inherit a viewer's filtered catalog.
	lib := library.Library{Store: a.store, Client: owner}
	files, err := lib.Snapshot(ctx)
	if err != nil {
		return false, searchRetry
	}
	engine, cad := s.fingerprintEngine(ctx)
	item, err := a.index.Claim(ctx, owner, searchFiles(files, false), cad)
	if err != nil {
		return false, searchRetry
	}
	if item == nil {
		return false, 0
	}
	out := search.Completion{Ref: item.Ref, Lease: item.Lease, JobID: item.JobID}
	if item.NeedHash {
		out.SHA256 = searchDigest(ctx, lib, files[item.ID])
		if out.SHA256 == "" {
			out.RetrySeconds = searchRetry
		}
	}
	if item.NeedCAD && out.RetrySeconds == 0 {
		s.searchCAD(ctx, lib, engine, &out)
	}
	// Give even a timed-out admission a bounded chance to persist its job ID.
	finish, stop := context.WithTimeout(context.WithoutCancel(parent), 8*time.Second)
	defer stop()
	check, cancelCheck := context.WithTimeout(finish, 4*time.Second)
	current, err := lib.File(check, item.ID)
	cancelCheck()
	if errors.Is(err, library.ErrMissing) || (err == nil && current.Version != item.Version) {
		_ = a.index.Forget(finish, owner, item.Ref)
		return true, 0
	}
	if err != nil {
		// Preserve the job under its version and lease to avoid readmission.
		if out.JobID != nil {
			out.RetrySeconds = searchRetry
			_ = a.index.Complete(finish, owner, out)
		}
		return false, searchRetry
	}
	if err = a.index.Complete(finish, owner, out); err != nil {
		return false, searchRetry
	}
	return true, out.RetrySeconds
}

func searchDigest(ctx context.Context, lib library.Library, e library.Entry) string {
	r, err := lib.Store.Download(ctx, lib.Key(e.ID))
	if err != nil {
		return ""
	}
	defer r.Close()
	h := sha256.New()
	n, err := io.Copy(h, io.LimitReader(repeatContextReader{ctx, r}, e.Size+1))
	if err != nil || n != e.Size {
		return ""
	}
	return hex.EncodeToString(h.Sum(nil))
}
