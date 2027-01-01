package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/tileforge/octoconv/internal/auth"
	"github.com/tileforge/octoconv/internal/clients"
	"github.com/tileforge/octoconv/internal/library"
)

type automationStore interface {
	library.Store
	WalkLibraries(context.Context, func(uuid.UUID) bool) error
}

type automationRunner struct {
	store   automationStore
	enabled func(context.Context, uuid.UUID) (bool, error)
	wake    chan uuid.UUID
}

// StartLibraryAutomation is called once before the HTTP listeners start.
// Work survives a closed browser. S3 conditional writes arbitrate claims
// across API replicas. Only the authenticated client's ID crosses the queue.
func (s *Server) StartLibraryAutomation(ctx context.Context, enabled func(context.Context, uuid.UUID) (bool, error)) <-chan struct{} {
	done := make(chan struct{})
	store, ok := s.storage.(automationStore)
	if !ok || enabled == nil {
		close(done)
		return done
	}
	a := &automationRunner{store: store, enabled: enabled, wake: make(chan uuid.UUID, 128)}
	s.automation = a
	go func() {
		defer close(done)
		scanned := make(chan struct{})
		go func() { defer close(scanned); sweepLibraries(ctx, a.store, a.wake, 2*time.Minute, "automation") }()
		for {
			select {
			case <-ctx.Done():
				<-scanned
				return
			case id := <-a.wake:
				if ctx.Err() != nil {
					continue
				}
				if s.dispatchAutomation(ctx, id) {
					a.signal(id)
				}
			}
		}
	}()
	return done
}

func (a *automationRunner) signal(client uuid.UUID) {
	select {
	case a.wake <- client:
	default: // The periodic sweep also covers a full wake-up channel.
	}
}
func (s *Server) notifyAutomation(w http.ResponseWriter, lib library.Library, e library.Entry) {
	if e.Matched && s.automation != nil {
		w.Header().Set("X-Octoconv-Rule-Matched", "v1")
		s.automation.signal(lib.Client)
	}
}

func sweepLibraries(ctx context.Context, store automationStore, wake chan<- uuid.UUID, period time.Duration, task string) {
	ticker := time.NewTicker(period)
	defer ticker.Stop()
	for {
		err := store.WalkLibraries(ctx, func(id uuid.UUID) bool {
			select {
			case <-ctx.Done():
				return false
			case wake <- id:
				return true
			}
		})
		if err != nil && ctx.Err() == nil {
			log.Printf("library %s scan failed", task)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (s *Server) dispatchAutomation(parent context.Context, id uuid.UUID) bool {
	lib := library.Library{Store: s.automation.store, Client: id}
	ctx, cancel := context.WithTimeout(parent, 2*time.Minute)
	defer cancel()
	run, ok, err := lib.Claim(ctx)
	if err != nil {
		log.Printf("library automation claim failed client=%s", id)
		return false
	}
	if !ok {
		return false
	}
	state, reason, job := s.runAutomation(ctx, lib, run)
	// A slow submission can exhaust the dispatch timeout. Give the result
	// its own bounded deadline, including during graceful shutdown.
	finish, stop := context.WithTimeout(context.WithoutCancel(parent), 8*time.Second)
	defer stop()
	if err := lib.Finish(finish, run.ID, state, reason, job); err != nil {
		log.Printf("library automation status unavailable client=%s run=%s job=%s", id, run.ID, job)
	}
	return true
}

// Only the standard job intake writes this in-process response. Never expose
// raw validation errors, object keys or workflow internals in the journal.
type admissionReply struct {
	header http.Header
	status int
	bytes.Buffer
}

func (out *admissionReply) Header() http.Header  { return out.header }
func (out *admissionReply) WriteHeader(code int) { out.status = code }

func (s *Server) runAutomation(ctx context.Context, lib library.Library, run library.Run) (state, reason, jobID string) {
	state, reason = library.Unknown, "interrupted"
	defer func() {
		if recover() != nil {
			log.Printf("library automation interrupted client=%s run=%s", lib.Client, run.ID)
			state, reason, jobID = library.Unknown, "interrupted", ""
		}
	}()
	enabled, err := s.automation.enabled(ctx, lib.Client)
	if err != nil {
		return library.Rejected, "unavailable", ""
	}
	if !enabled {
		return library.Skipped, "disabled", ""
	}
	ctx = auth.WithClient(ctx, &clients.Client{ID: lib.Client})
	out := &admissionReply{header: make(http.Header)}
	if !acquireRepeat(out) {
		return library.Rejected, "busy", ""
	}
	defer func() { <-repeatSlots }()
	r, err := http.NewRequestWithContext(ctx, http.MethodPost, "/v1/jobs", nil)
	if err != nil {
		return library.Rejected, "unavailable", ""
	}
	source, ok := s.loadLibrarySource(out, r, run.FileID)
	if !ok {
		return out.result()
	}
	if source.job.SourceFormat != run.Rule.Source {
		return library.Skipped, "file_changed", ""
	}
	limit, ok := s.jobAdmission(out, ctx)
	if !ok {
		return out.result()
	}
	engine, deadline, err := s.automationAction(ctx, lib.Client, run.Rule)
	if errors.Is(err, library.ErrInvalid) {
		return library.Rejected, "action_unavailable", ""
	}
	if err != nil {
		return library.Rejected, "unavailable", ""
	}
	op, target := run.Rule.Operation, run.Rule.Target
	if run.Rule.Workflow != "" {
		op, target = operationConv, ""
		source.workflow = run.Rule.Workflow
		source.deadline = deadline.Format(time.RFC3339)
	}
	s.submitStored(out, r, source, engine, limit, op, target, nil, nil)
	return out.result()
}

func (out *admissionReply) result() (string, string, string) {
	var answer struct {
		ID   uuid.UUID `json:"job_id"`
		Code string    `json:"code"`
	}
	if json.Unmarshal(out.Bytes(), &answer) != nil {
		return library.Unknown, "interrupted", ""
	}
	if (out.status == 201 || out.status == 202) && answer.ID != uuid.Nil {
		return library.Submitted, "", answer.ID.String()
	}
	if out.status >= 500 && answer.Code != "admission_paused" {
		return library.Unknown, "interrupted", ""
	}
	if answer.Code == "" {
		answer.Code = "rejected"
	}
	return library.Rejected, answer.Code, ""
}
