package api

import (
	"context"
	"errors"
	"io"
	"mime/multipart"
	"net/http"
	"os"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/tileforge/octoconv/internal/antivirus"
	"github.com/tileforge/octoconv/internal/auth"
	"github.com/tileforge/octoconv/internal/clients"
	"github.com/tileforge/octoconv/internal/errcode"
	"github.com/tileforge/octoconv/internal/jobs"
)

type fileScanner interface {
	Scan(context.Context, antivirus.Input) antivirus.Report
}

func (s *Server) SetAntivirus(policies scanPolicies, scanner fileScanner) {
	s.scanPolicies = policies
	s.scanner = scanner
}

func (s *Server) scanPolicy(w http.ResponseWriter, r *http.Request) (string, bool) {
	mode, err := s.scanMode(r.Context())
	if err != nil {
		writeError(w, 503, errcode.ScanUnavailable, "could not verify antivirus policy")
		return "", false
	}
	return mode, true
}

func (s *Server) scanRequested(w http.ResponseWriter, r *http.Request) (string, bool) {
	mode, ok := s.scanPolicy(w, r)
	if !ok {
		return "", false
	}
	// Use only the query and already-parsed fields. A duplicate option
	// must not hide an explicit request for a scan.
	values := r.URL.Query()["scan"]
	if r.MultipartForm != nil {
		values = append(values, r.MultipartForm.Value["scan"]...)
	}
	flag := ""
	if len(values) == 1 {
		flag = values[0]
	}
	if len(values) > 1 || (len(values) == 1 && flag != "true" && flag != "false") {
		writeError(w, 422, errcode.InvalidRequest, "scan must be true or false")
		return "", false
	}
	if flag == "true" && mode == clients.ScanDisabled {
		writeError(w, 422, errcode.ScanDisabled, "antivirus disabled for this client")
		return "", false
	}
	if mode == clients.ScanRequired || flag == "true" {
		return mode, true
	}
	return "", true
}

func (s *Server) scanFile(ctx context.Context, mode string, src io.ReaderAt, size int64) antivirus.Report {
	client, ok := auth.ClientFromContext(ctx)
	if !ok || s.scanner == nil {
		return antivirus.Report{Verdict: antivirus.Error, Reason: "unavailable", Checked: time.Now().UTC()}
	}
	return s.scanner.Scan(ctx, antivirus.Input{Client: client.ID, Policy: mode, File: src, Size: size})
}

func (s *Server) scanPart(ctx context.Context, mode string, fh *multipart.FileHeader) antivirus.Report {
	f, err := fh.Open()
	if err != nil {
		return antivirus.Report{Verdict: antivirus.Error, Reason: "read_failed", Checked: time.Now().UTC()}
	}
	defer f.Close()
	return s.scanFile(ctx, mode, f, fh.Size)
}

func allowScanned(w http.ResponseWriter, report antivirus.Report) bool {
	if report.ID != uuid.Nil {
		w.Header().Add("X-Octoconv-Scan-Id", report.ID.String())
	}
	switch report.Verdict {
	case antivirus.Clean:
		return true
	case antivirus.Detected:
		writeError(w, 422, errcode.ThreatDetected, "antivirus detected a threat")
	case antivirus.Incomplete:
		writeError(w, 422, errcode.ScanIncomplete, "antivirus could not complete the scan")
	default:
		w.Header().Set("Retry-After", "5")
		writeError(w, 503, errcode.ScanUnavailable, "antivirus unavailable")
	}
	return false
}

// Run before format parsers, uploads or any job creation. Reopening each
// immutable multipart section gives the scanner and the worker the same bytes.
func (s *Server) scanIntake(w http.ResponseWriter, r *http.Request) bool {
	mode, ok := s.scanRequested(w, r)
	if !ok || mode == "" {
		return ok
	}
	if r.MultipartForm == nil {
		return true
	}
	parts := r.MultipartForm.File[formFieldFile]
	if len(parts) > jobs.MaxInputParts {
		writeError(w, 422, errcode.InvalidRequest, "too many files in one job")
		return false
	}
	ctx, cancel := context.WithTimeout(r.Context(), 45*time.Second)
	defer cancel()
	for _, fh := range parts {
		if !allowScanned(w, s.scanPart(ctx, mode, fh)) {
			return false
		}
	}
	return true
}

func (s *Server) handleScan(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	if r.Method == http.MethodGet {
		mode, ok := s.scanPolicy(w, r)
		if ok {
			writeJSON(w, 200, map[string]string{"mode": mode})
		}
		return
	}
	mode, ok := s.scanPolicy(w, r)
	if !ok {
		return
	}
	if mode == clients.ScanDisabled {
		writeError(w, 422, errcode.ScanDisabled, "antivirus disabled for this client")
		return
	}
	rc, start := s.armIntakeDeadline(w)
	select {
	case s.createIntakeSem <- struct{}{}:
		defer func() { dropMultipartForm(r); <-s.createIntakeSem }()
	default:
		w.Header().Set("Retry-After", "5")
		writeError(w, 429, errcode.IntakeBusy, createIntakeBusyMessage)
		return
	}
	limit, allowed := s.jobAdmission(w, r.Context())
	if !allowed {
		return
	}
	r.Body = s.newIntakeReader(w, r.Body, rc, start, limit)
	if err := parseIntakeForm(r); err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) || errors.Is(err, errFormFieldsTooLarge) {
			writeError(w, 413, errcode.PayloadTooLarge, "file exceeds upload limit")
		} else {
			writeError(w, 400, errcode.InvalidRequest, "invalid multipart form")
		}
		return
	}
	if r.MultipartForm == nil || len(r.MultipartForm.File) != 1 || len(r.MultipartForm.File[formFieldFile]) != 1 {
		writeError(w, 400, errcode.InvalidRequest, "expected one file")
		return
	}
	result := s.scanPart(r.Context(), mode, r.MultipartForm.File[formFieldFile][0])
	if result.ID == uuid.Nil {
		writeError(w, 503, errcode.ScanUnavailable, "could not create a scan report")
		return
	}
	writeJSON(w, 200, result)
}

// Library uploads are bare request bodies. Stage a private, bounded copy so
// exactly the bytes inspected are passed on, even for a one-shot stream.
func (s *Server) scannedReader(w http.ResponseWriter, r *http.Request, mode string, src io.Reader, size int64) (*os.File, bool) {
	f, err := os.CreateTemp("", "octoconv-antivirus-*")
	if err != nil {
		writeError(w, 503, errcode.ScanUnavailable, "antivirus staging unavailable")
		return nil, false
	}
	if err = os.Remove(f.Name()); err != nil {
		f.Close()
		writeError(w, 503, errcode.ScanUnavailable, "antivirus staging unavailable")
		return nil, false
	}
	n, err := io.Copy(f, io.LimitReader(src, size+1))
	if err != nil || n != size {
		f.Close()
		writeError(w, 400, errcode.InvalidRequest, "could not read full input")
		return nil, false
	}
	if !allowScanned(w, s.scanFile(r.Context(), mode, f, size)) {
		f.Close()
		return nil, false
	}
	return f, true
}

func (s *Server) handleScanReport(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	reader, ok := s.scanner.(interface {
		Report(context.Context, uuid.UUID, uuid.UUID) (antivirus.Report, error)
	})
	client, authOK := auth.ClientFromContext(r.Context())
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if !authOK || !ok || err != nil {
		writeError(w, 404, errcode.NotFound, "scan report not found")
		return
	}
	report, err := reader.Report(r.Context(), client.ID, id)
	if err != nil {
		writeError(w, 404, errcode.NotFound, "scan report not found")
		return
	}
	writeJSON(w, 200, report)
}
