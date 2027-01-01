package api

import (
	"context"
	"errors"
	"io"
	"mime"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/tileforge/octoconv/internal/accounts"
	"github.com/tileforge/octoconv/internal/auth"
	"github.com/tileforge/octoconv/internal/errcode"
	"github.com/tileforge/octoconv/internal/jobs"
	"github.com/tileforge/octoconv/internal/library"
	"github.com/tileforge/octoconv/internal/storage"
)

func (s *Server) fileLibrary(r *http.Request) (library.Library, bool) {
	store, ok := s.storage.(library.Store)
	client, authenticated := auth.ClientFromContext(r.Context())
	if !ok || !authenticated || client.ID == uuid.Nil {
		return library.Library{}, false
	}
	session, _ := sessionOf(r)
	return library.Library{Store: store, Client: client.ID, ReadOnly: session.Role == accounts.Viewer}, true
}

var librarySlots = make(chan struct{}, 4)

// Cap all preview requests, including those polling workers, separately
// from the smaller pool that performs storage and image work.
var previewRequests = make(chan struct{}, 12)

func (s *Server) libraryGate(next http.Handler) http.Handler {
	return s.libraryAccess(next, librarySlots)
}

func (s *Server) previewGate(next http.Handler) http.Handler {
	return s.libraryAccess(next, previewRequests)
}

func (s *Server) libraryAccess(next http.Handler, slots chan struct{}) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "private, no-store")
		lib, ok := s.fileLibrary(r)
		if !ok || lib.ReadOnly && r.Method != http.MethodGet {
			sourceMissing(w)
			return
		}
		select {
		case slots <- struct{}{}:
			defer func() { <-slots }()
		default:
			w.Header().Set("Retry-After", "1")
			writeError(w, 429, errcode.IntakeBusy, "library busy")
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Minute)
		defer cancel()
		// Context cancellation stops storage reads, but a slow peer can
		// also block Write while holding one of the shared library slots.
		controller := http.NewResponseController(w)
		deadline, _ := ctx.Deadline()
		_ = controller.SetWriteDeadline(deadline)
		defer controller.SetWriteDeadline(time.Time{})
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

func libraryError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, library.ErrMissing), errors.Is(err, storage.ErrNotFound), errors.Is(err, jobs.ErrNotFound):
		sourceMissing(w)
	case errors.Is(err, library.ErrInvalid):
		writeError(w, 422, errcode.InvalidRequest, "invalid library item")
	case errors.Is(err, library.ErrDuplicateRule), errors.Is(err, library.ErrRuleLimit), errors.Is(err, library.ErrFolderUsed), errors.Is(err, library.ErrConflict), errors.Is(err, library.ErrNotEmpty), errors.Is(err, library.ErrFull), errors.Is(err, library.ErrDuplicate):
		writeError(w, 409, errcode.InvalidRequest, err.Error())
	default:
		writeError(w, 503, errcode.InternalError, "library storage unavailable")
	}
}

// Attachments are stored without a detected format. A normalized suffix
// is only a routing hint. Normal job intake still validates the bytes.
func resolveLibraryFormat(e *library.Entry) {
	if e.Format == "" {
		e.Format = archiveInputFormat(e.Name)
	}
}

func (s *Server) listLibrary(w http.ResponseWriter, r *http.Request) {
	lib, _ := s.fileLibrary(r)
	q := r.URL.Query()
	f := library.Filter{FolderID: q.Get("folder"), Search: q.Get("q"), Favorites: q.Get("favorites") == "true"}
	var err error
	if q.Has("offset") {
		f.Offset, err = strconv.Atoi(q.Get("offset"))
	}
	if err != nil || f.Offset < 0 || len(f.Search) > 512 || (q.Has("favorites") && q.Get("favorites") != "false" && !f.Favorites) {
		writeError(w, 400, errcode.InvalidRequest, "invalid library filter")
		return
	}
	result, err := lib.List(r.Context(), f)
	if err != nil {
		libraryError(w, err)
		return
	}
	for i := range result.Files {
		resolveLibraryFormat(&result.Files[i])
	}
	writeJSON(w, 200, result)
}

func (s *Server) createFolder(w http.ResponseWriter, r *http.Request) {
	lib, _ := s.fileLibrary(r)
	var name string
	if !clientField(w, r, map[string]any{"name": &name}) {
		return
	}
	lib.Reclaim(r.Context())
	entry, err := lib.CreateFolder(r.Context(), name)
	if err != nil {
		libraryError(w, err)
		return
	}
	writeJSON(w, 201, entry)
}

func (s *Server) updateLibrary(w http.ResponseWriter, r *http.Request) {
	lib, _ := s.fileLibrary(r)
	var version, name, folder string
	var favorite *bool
	if !clientField(w, r, map[string]any{"version": &version, "name": &name, "folder_id": &folder, "favorite": &favorite}) {
		return
	}
	if favorite == nil || uuid.Validate(version) != nil {
		libraryError(w, library.ErrInvalid)
		return
	}
	entry, err := lib.Update(r.Context(), chi.URLParam(r, "file_id"), version, name, folder, *favorite)
	if err != nil {
		libraryError(w, err)
		return
	}
	s.notifyAutomation(w, lib, entry)
	s.notifySearch(lib.Client)
	writeJSON(w, 200, entry)
}

func (s *Server) deleteLibrary(w http.ResponseWriter, r *http.Request) {
	lib, _ := s.fileLibrary(r)
	version := r.URL.Query().Get("version")
	if uuid.Validate(version) != nil {
		libraryError(w, library.ErrInvalid)
		return
	}
	if err := lib.Delete(r.Context(), chi.URLParam(r, "file_id"), version); err != nil {
		libraryError(w, err)
		return
	}
	s.forgetSearch(lib.Client, chi.URLParam(r, "file_id"), version)
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) downloadLibrary(w http.ResponseWriter, r *http.Request) {
	lib, _ := s.fileLibrary(r)
	e, err := lib.File(r.Context(), chi.URLParam(r, "file_id"))
	if err != nil {
		libraryError(w, err)
		return
	}
	key := lib.Key(e.ID)
	size, err := lib.Store.ObjectSize(r.Context(), key)
	if err != nil {
		libraryError(w, err)
		return
	}
	if size != e.Size {
		sourceMissing(w)
		return
	}
	reader, err := lib.Store.Download(r.Context(), key)
	if err != nil {
		libraryError(w, err)
		return
	}
	defer reader.Close()
	if s.accounts != nil && !s.sessionActive(r) {
		workspaceError(w, accounts.ErrDenied)
		return
	}
	w.Header().Set("Content-Security-Policy", "sandbox; default-src 'none'; frame-ancestors 'none'")
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": e.Name}))
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cross-Origin-Resource-Policy", "same-origin")
	w.Header().Set("Content-Length", strconv.FormatInt(e.Size, 10))
	if _, err = io.CopyN(w, reader, e.Size); err != nil {
		panic(http.ErrAbortHandler)
	}
}

// Reuse the create intake budget and deadlines. Stream a known-length body
// to storage without buffering multipart form fields or trusting a path.
func (s *Server) uploadLibrary(w http.ResponseWriter, r *http.Request) {
	lib, _ := s.fileLibrary(r)
	rc, start := s.armIntakeDeadline(w)
	name, err := url.PathUnescape(r.Header.Get("X-Octoconv-Filename"))
	if err != nil || !library.ValidName(name) || r.ContentLength <= 0 || r.Header.Get("Content-Type") != "application/octet-stream" {
		writeError(w, 400, errcode.InvalidRequest, "expected a named, nonempty file with known length")
		return
	}
	select {
	case s.createIntakeSem <- struct{}{}:
		defer func() { <-s.createIntakeSem }()
	default:
		writeError(w, 429, errcode.IntakeBusy, createIntakeBusyMessage)
		return
	}
	ctx := r.Context()
	policy, err := s.serverPolicy(ctx)
	if err != nil {
		libraryError(w, err)
		return
	}
	limit := min(library.MaxBytes, s.uploadLimit(policy))
	if r.ContentLength > limit {
		writeError(w, 413, errcode.PayloadTooLarge, "file exceeds library upload limit")
		return
	}
	lib.Reclaim(ctx)
	r.Body = s.newIntakeReader(w, r.Body, rc, start, limit)
	mode, ok := s.scanRequested(w, r)
	if !ok {
		return
	}
	var input io.Reader = r.Body
	if mode != "" {
		f, ok := s.scannedReader(w, r, mode, r.Body, r.ContentLength)
		if !ok {
			return
		}
		defer f.Close()
		input = io.NewSectionReader(f, 0, r.ContentLength)
	}
	item := library.Entry{Name: name, FolderID: r.URL.Query().Get("folder"), Kind: library.Upload, Format: archiveInputFormat(name), Size: r.ContentLength}
	entry, err := lib.Add(ctx, item, func(key string) error {
		if err := s.storage.Upload(ctx, key, input, r.ContentLength, "application/octet-stream"); err != nil {
			return err
		}
		if !s.sessionActive(r) {
			return library.ErrMissing
		}
		return nil
	})
	if err != nil {
		libraryError(w, err)
		return
	}
	s.notifyAutomation(w, lib, entry)
	s.notifySearch(lib.Client)
	writeJSON(w, 201, entry)
}

func (s *Server) saveLibrary(w http.ResponseWriter, r *http.Request) {
	lib, _ := s.fileLibrary(r)
	var rawID, side, folder string
	var ordinal *int
	if !clientField(w, r, map[string]any{"job_id": &rawID, "side": &side, "folder_id": &folder, "ordinal": &ordinal}) {
		return
	}
	id, err := uuid.Parse(rawID)
	if err != nil || ordinal == nil || *ordinal < 0 || (side != library.Source && side != library.Result) {
		libraryError(w, library.ErrInvalid)
		return
	}
	ctx := r.Context()
	item, key, err := s.libraryArtifact(ctx, lib.Client, id, side, *ordinal)
	if err != nil {
		libraryError(w, err)
		return
	}
	if item.Size > library.MaxBytes {
		writeError(w, 413, errcode.PayloadTooLarge, "file exceeds library size limit")
		return
	}
	mode, ok := s.scanRequested(w, r)
	if !ok {
		return
	}
	var upload io.Reader
	if mode != "" {
		src, err := lib.Store.Download(ctx, key)
		if err != nil {
			libraryError(w, err)
			return
		}
		f, valid := s.scannedReader(w, r, mode, src, item.Size)
		src.Close()
		if !valid {
			return
		}
		defer f.Close()
		upload = io.NewSectionReader(f, 0, item.Size)
	}
	resolveLibraryFormat(&item)
	item.FolderID = folder
	lib.Reclaim(ctx)
	entry, err := lib.Add(ctx, item, func(dst string) error {
		if upload != nil {
			if err := s.storage.Upload(ctx, dst, upload, item.Size, "application/octet-stream"); err != nil {
				return err
			}
		} else if err := lib.Store.Copy(ctx, key, dst); err != nil {
			return err
		}
		if !s.sessionActive(r) {
			return library.ErrMissing
		}
		return nil
	})
	if err != nil {
		libraryError(w, err)
		return
	}
	s.notifyAutomation(w, lib, entry)
	s.notifySearch(lib.Client)
	writeJSON(w, 201, entry)
}

// Resolve the requested ordinal only after checking the owning client. Neither
// keys, sizes nor names come from the caller, including for secondary outputs.
func (s *Server) libraryArtifact(ctx context.Context, client, id uuid.UUID, side string, ordinal int) (library.Entry, string, error) {
	var none library.Entry
	job, err := s.repo.Get(ctx, id)
	if err != nil {
		return none, "", err
	}
	if job == nil || job.ID != id || job.ClientID != client {
		return none, "", library.ErrMissing
	}
	if side == library.Source {
		repo, ok := s.repo.(archiveInputs)
		if !ok {
			return none, "", library.ErrMissing
		}
		inputs, err := repo.Inputs(ctx, id)
		if err != nil {
			return none, "", err
		}
		for _, in := range inputs {
			if in.Ordinal == ordinal && in.ObjectKey == storage.InputKey(id, ordinal, in.Filename) {
				return library.Entry{Name: in.Filename, Kind: side, Format: in.Format, Size: in.SizeBytes}, in.ObjectKey, nil
			}
		}
	} else if job.Status == jobs.StatusDone {
		outputs, err := s.repo.Outputs(ctx, id)
		if err != nil {
			return none, "", err
		}
		for _, out := range outputs {
			if out.Ordinal != ordinal || !strings.HasPrefix(out.ObjectKey, "results/"+id.String()+"/") || path.Clean(out.ObjectKey) != out.ObjectKey {
				continue
			}
			name := out.Filename
			// Workers often publish the generic name out.ext. Carry the
			// original stem into the library without changing the job.
			if strings.TrimSuffix(name, path.Ext(name)) == "out" {
				if repo, ok := s.repo.(archiveInputs); ok {
					inputs, err := repo.Inputs(ctx, id)
					if err != nil {
						return none, "", err
					}
					if len(inputs) > 0 && inputs[0].Ordinal == 0 {
						base := inputs[0].Filename
						candidate := strings.TrimSuffix(base, path.Ext(base)) + path.Ext(name)
						if library.ValidName(candidate) {
							name = candidate
						}
					}
				}
			}
			return library.Entry{Name: name, Kind: side, Format: out.Format, Size: out.SizeBytes}, out.ObjectKey, nil
		}
	}
	return none, "", library.ErrMissing
}

func (s *Server) loadLibrarySource(w http.ResponseWriter, r *http.Request, id string) (repeatSource, bool) {
	lib, ok := s.fileLibrary(r)
	store, canRepeat := s.storage.(repeatStorage)
	if !ok || !canRepeat || lib.ReadOnly {
		sourceMissing(w)
		return repeatSource{}, false
	}
	e, err := lib.File(r.Context(), id)
	if err != nil {
		libraryError(w, err)
		return repeatSource{}, false
	}
	resolveLibraryFormat(&e)
	return repeatSource{version: e.Version, job: &jobs.Job{ClientID: lib.Client, SourceFormat: e.Format},
		inputs: []jobs.Input{{Filename: e.Name, ObjectKey: lib.Key(e.ID), Format: e.Format, SizeBytes: e.Size}}, store: store}, true
}
