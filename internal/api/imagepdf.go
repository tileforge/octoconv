package api

import (
	"context"
	"errors"

	"github.com/tileforge/octoconv/internal/convert"
	"github.com/tileforge/octoconv/internal/workerproto"
)

// ImagePDF is a protocol-only capability. It shares image limits but must
// never be routed to libvips or advertised without an active approval.
func (s *Server) imagePDF(ctx context.Context) (workerproto.Match, bool, error) {
	if !s.imagePDFAdmission || s.catalog == nil || !workerproto.ImageBudgetFits(s.engineTimeouts[convert.EngineImage]) {
		return workerproto.Match{}, false, nil
	}
	m, found, err := s.catalog.Lookup(ctx, convert.OperationConvert, "png", "pdf")
	return m, found && m.CapabilityID == workerproto.ImagePDFCapability && m.CapabilityVersion == 1 &&
		m.ClientOperation == convert.OperationConvert && m.LegacyEngine == "" && m.LegacyOperation == "", err
}

type fingerprintAdmissionKey struct{}

// Only the library indexer may request this internal operation. Both pair
// resolution and the normal multipart admission inherit the same context.
func withFingerprintAdmission(ctx context.Context) context.Context {
	return context.WithValue(ctx, fingerprintAdmissionKey{}, true)
}

// A known static pair may be returned without a pin. Each engine's
// admission policy decides whether it requires a protocol owner.
func (s *Server) resolveJobPair(ctx context.Context, op, source, target string) (string, workerproto.Match, bool, error) {
	if op == workerproto.FingerprintOperation && ctx.Value(fingerprintAdmissionKey{}) != true {
		return "", workerproto.Match{}, false, nil
	}
	if workerproto.IsDataOperation(op) {
		engine := workerproto.DataRoute(op, source, target)
		if s.catalog == nil || engine == "" || !s.previewBudgetFits(engine) {
			return "", workerproto.Match{}, false, nil
		}
		m, ok, err := s.catalog.Lookup(ctx, op, source, target)
		return engine, m, ok && m.MatchesDataPair(op, source, target), err
	}
	if op == workerproto.DrawingOperation {
		if s.catalog == nil || !workerproto.DrawingPair(source, target) || !s.previewBudgetFits(convert.EngineCAD) {
			return "", workerproto.Match{}, false, nil
		}
		m, ok, err := s.catalog.Lookup(ctx, op, source, target)
		return convert.EngineCAD, m, ok && m.MatchesDrawing(), err
	}
	if op == workerproto.RepairOperation {
		if s.catalog == nil || !workerproto.RepairPair(source, target) || !s.previewBudgetFits(convert.EngineCAD) {
			return "", workerproto.Match{}, false, nil
		}
		m, ok, err := s.catalog.Lookup(ctx, op, source, target)
		return convert.EngineCAD, m, ok && m.MatchesRepair(), err
	}
	if op == workerproto.CompareOperation {
		if s.catalog == nil || !workerproto.ComparePair(source, target) || !s.previewBudgetFits(convert.EngineCAD) {
			return "", workerproto.Match{}, false, nil
		}
		m, ok, err := s.catalog.Lookup(ctx, op, source, target)
		return convert.EngineCAD, m, ok && m.MatchesComparePair(source, target), err
	}
	if op == workerproto.TemplateOperation {
		match, ok, err := s.templateWorker(ctx, source, target)
		return convert.EngineDocument, match, ok, err
	}
	if op == convert.OperationPDF {
		m, ok, err := s.pdfTools(ctx, source, target)
		return convert.EngineDocument, m, ok, err
	}
	if op == convert.OperationStoryboard {
		m, ok, err := s.storyboard(ctx, source, target)
		return convert.EngineAV, m, ok, err
	}
	if workerproto.DocParsePair(op, source, target) {
		match, ok, err := s.docParse(ctx, target)
		return convert.EngineDocument, match, ok, err
	}
	if workerproto.ImagePDFPair(op, source, target) {
		m, ok, err := s.imagePDF(ctx)
		return convert.EngineImage, m, ok, err
	}
	if engine := workerproto.PreviewEngine(op, source, target); engine != "" {
		if s.catalog == nil || !s.previewBudgetFits(engine) {
			return "", workerproto.Match{}, false, nil
		}
		m, found, err := s.catalog.Lookup(ctx, op, source, target)
		return engine, m, found && m.MatchesPreview(engine), err
	}
	engine, ok := convert.Default.EngineForOp(op, source, target)
	if ok && engine == convert.EngineCAD && target == "glb" {
		if s.catalog == nil || !s.previewBudgetFits(engine) {
			return "", workerproto.Match{}, false, nil
		}
		m, found, err := s.catalog.Lookup(ctx, op, source, target)
		return engine, m, found && m.CapabilityID == "octoconv.convert.cad" && m.CapabilityVersion == 2 &&
			m.LegacyOperation == op && m.LegacyEngine == engine && m.ClientOperation == op, err
	}
	if !ok || s.catalog == nil {
		return engine, workerproto.Match{}, ok, nil
	}
	m, found, err := s.catalog.Lookup(ctx, op, source, target)
	if err != nil {
		return "", workerproto.Match{}, false, err
	}
	if !found {
		return engine, workerproto.Match{}, true, nil
	}
	if m.LegacyEngine == "" || m.CapabilityID == workerproto.ImagePDFCapability {
		return "", workerproto.Match{}, false, nil
	}
	if m.LegacyEngine != engine {
		return "", workerproto.Match{}, false, errors.New("catalog engine mismatch")
	}
	if m.LegacyOperation != op {
		return engine, workerproto.Match{}, true, nil
	}
	return engine, m, true, nil
}
