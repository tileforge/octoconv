package api

import (
	"net/http"

	"github.com/tileforge/octoconv/internal/accounts"
	"github.com/tileforge/octoconv/internal/convert"
	"github.com/tileforge/octoconv/internal/workerproto"
)

// engineFormats is the JSON shape for a single engine class in the
// GET /v1/formats response: its supported (source, target) pairs, each
// rendered as a two-element [from, to] array.
type engineFormats struct {
	Pairs [][2]string `json:"pairs"`
}

// handleListFormats returns the registry-derived capability map (D-06):
// for each engine class, the (source, target) pairs convert.Default
// actually supports -- reshaped from convert.Default.Classes(), never a
// hardcoded pair list that can drift from the real registry.
func (s *Server) handleListFormats(w http.ResponseWriter, r *http.Request) {
	// Discover operator controls without probing a protected route on every
	// client login. Each worker route still authorizes the current request.
	w.Header().Set("Cache-Control", "private, no-store")
	if s.scanPolicies != nil {
		if mode, err := s.scanMode(r.Context()); err == nil {
			w.Header().Set("X-Octoconv-Antivirus", mode)
		}
	}
	w.Header().Set("X-Octoconv-Previews", "v1")
	session, _ := sessionOf(r)
	if _, canStream := s.storage.(archiveDownloader); canStream && session.Role != accounts.Viewer {
		w.Header().Set("X-Octoconv-Sync-Jobs", "v1")
	}
	if lib, ok := s.fileLibrary(r); ok {
		access := "write"
		if lib.ReadOnly {
			access = "read"
		}
		w.Header().Set("X-Octoconv-Library", access)
		if s.search != nil {
			w.Header().Set("X-Octoconv-Library-Search", "v1")
		}
		// A thumbnail cache miss admits a job from the saved source.
		if _, canRepeat := s.storage.(repeatStorage); canRepeat && !lib.ReadOnly {
			w.Header().Set("X-Octoconv-Library-Previews", "v1")
		}
		if !lib.ReadOnly && s.automation != nil {
			w.Header().Set("X-Octoconv-Automations", "v1")
		}
	}
	if s.mediaSourceAllowed(r) {
		w.Header().Set("X-Octoconv-Media-Source", "v1")
	}
	if s.sourceViewAllowed(r) {
		w.Header().Set("X-Octoconv-Source-View", "v1")
		w.Header().Set("X-Octoconv-Text-Source", "v1")
		w.Header().Set("X-Octoconv-Sheet-Source", "v1")
		w.Header().Set("X-Octoconv-EPUB-Source", "v1")
	}
	if _, ok := s.catalog.(availabilityCatalog); ok {
		w.Header().Set("X-Octoconv-Capabilities", "v1")
	}
	if s.workflows != nil {
		w.Header().Set("X-Octoconv-Workflows", s.workflowAccess(r))
	}
	if s.diagnostics.UIEnabled() {
		w.Header().Set("X-Octoconv-Diagnostics", "v1")
	}
	if s.accounts != nil && s.isOperator(r) {
		w.Header().Set("X-Octoconv-Users", "v1")
	}
	if _, ok := s.repo.(queueAdmin); ok && s.canOperate(r) {
		w.Header().Set("X-Octoconv-Queue", "v1")
	}
	if s.notifications != nil && s.canOperate(r) {
		w.Header().Set("X-Octoconv-Notifications", "v1")
	}
	if s.settings != nil && s.isOperator(r) {
		w.Header().Set("X-Octoconv-Settings", "v1")
		if _, ok := s.settings.(previewSettingsStore); ok {
			w.Header().Set("X-Octoconv-Preview-Settings", "v1")
		}
	}
	if s.storageAdmin != nil && s.isOperator(r) {
		w.Header().Set("X-Octoconv-Storage", "v1")
	}
	if s.auditLog != nil && s.isOperator(r) {
		w.Header().Set("X-Octoconv-Audit", "v1")
	}
	if s.clientAdmin != nil && s.isOperator(r) {
		w.Header().Set("X-Octoconv-Clients", "v1")
		w.Header().Set("X-Octoconv-Client-Limits", "v1")
		if _, ok := s.repo.(activeJobReader); ok {
			w.Header().Set("X-Octoconv-Client-Jobs", "v1")
		}
		if _, ok := s.usageRepo.(clientUsageReader); ok {
			w.Header().Set("X-Octoconv-Client-Usage", "v1")
		}
	}
	if s.backups != nil && s.isOperator(r) {
		w.Header().Set("X-Octoconv-Backups", "v1")
	}
	if s.workers != nil && s.canOperate(r) {
		w.Header().Set("X-Octoconv-Workers", "dispatch")
		if s.installer != nil && s.isOperator(r) {
			w.Header().Set("X-Octoconv-Worker-Packages", "v1")
		}
		if s.workerEnrollment != nil && s.isOperator(r) {
			w.Header().Set("X-Octoconv-Enrollment", "v1")
		}
	}
	classes := convert.Default.Classes()

	// Only the new conversion worker can produce a GLB. Use the same
	// snapshot in the legacy and operation-specific views.
	models := map[string]bool{}
	for _, p := range classes[convert.EngineCAD] {
		if p.To == "glb" {
			_, _, ok, err := s.resolveJobPair(r.Context(), convert.OperationConvert, p.From, p.To)
			models[p.From] = ok && err == nil
		}
	}
	describe := func(pairs []convert.Pair) engineFormats {
		rendered := make([][2]string, 0, len(pairs))
		for _, p := range pairs {
			if p.To == "glb" && !models[p.From] {
				continue
			}
			rendered = append(rendered, [2]string{p.From, p.To})
		}
		return engineFormats{Pairs: rendered}
	}
	engines := make(map[string]engineFormats, len(classes))
	for class, pairs := range classes {
		engines[class] = describe(pairs)
	}

	// New {operation -> engine -> pairs} tree (57-04, D-10). Added
	// unconditionally, INCLUDING convert -- not "guarded on non-empty" --
	// because both the client and the two MCP entry points that plan 57-07
	// teaches about the operation field need somewhere to discover the full
	// operation list, rather than guess it.
	operationClasses := convert.Default.OperationClasses()
	operations := make(map[string]map[string]engineFormats, len(operationClasses))
	for operation, byEngine := range operationClasses {
		engines2 := make(map[string]engineFormats, len(byEngine))
		for class, pairs := range byEngine {
			engines2[class] = describe(pairs)
		}
		operations[operation] = engines2
	}

	if _, ready, err := s.templateWorker(r.Context(), "docx", "docx"); err == nil && ready {
		operations[workerproto.TemplateOperation] = map[string]engineFormats{
			convert.EngineDocument: {Pairs: [][2]string{{"docx", "docx"}, {"docx", "pdf"}}},
		}
	}
	if _, _, ready, err := s.resolveJobPair(r.Context(), workerproto.RepairOperation, "stl", "stl"); err == nil && ready {
		operations[workerproto.RepairOperation] = map[string]engineFormats{convert.EngineCAD: {Pairs: [][2]string{{"stl", "stl"}}}}
	}
	for _, op := range []string{workerproto.TabularOperation, workerproto.SearchableOperation, workerproto.DiagramOperation, workerproto.CutoutOperation, workerproto.OptimizeOperation} {
		byEngine := make(map[string]engineFormats)
		for _, p := range workerproto.DataPairs(op) {
			if engine, _, ready, err := s.resolveJobPair(r.Context(), op, p[0], p[1]); err == nil && ready {
				group := byEngine[engine]
				group.Pairs = append(group.Pairs, p)
				byEngine[engine] = group
			}
		}
		if len(byEngine) > 0 {
			operations[op] = byEngine
		}
	}
	var drawings [][2]string
	for _, source := range []string{"step", "iges", "stl"} {
		for _, target := range []string{"pdf", "svg"} {
			if _, _, ready, err := s.resolveJobPair(r.Context(), workerproto.DrawingOperation, source, target); err == nil && ready {
				drawings = append(drawings, [2]string{source, target})
			}
		}
	}
	if len(drawings) > 0 {
		operations[workerproto.DrawingOperation] = map[string]engineFormats{convert.EngineCAD: {Pairs: drawings}}
	}
	var comparisons [][2]string
	for _, from := range []string{"step", "pdf", "dxf"} {
		to := workerproto.CompareTarget(from)
		if _, _, ready, err := s.resolveJobPair(r.Context(), workerproto.CompareOperation, from, to); err == nil && ready {
			comparisons = append(comparisons, [2]string{from, to})
		}
	}
	if len(comparisons) > 0 {
		operations[workerproto.CompareOperation] = map[string]engineFormats{convert.EngineCAD: {Pairs: comparisons}}
	}
	if _, ready, err := s.pdfTools(r.Context(), "pdf", "pdf"); err == nil && ready {
		operations[convert.OperationPDF] = map[string]engineFormats{
			convert.EngineDocument: {Pairs: [][2]string{{"pdf", "pdf"}, {"pdf", "zip"}}},
		}
	}
	if f := s.storyboardFormats(r.Context()); len(f.Pairs) > 0 {
		operations[convert.OperationStoryboard] = map[string]engineFormats{convert.EngineAV: f}
	}
	for engine, f := range s.previewFormats(r.Context()) {
		operations[convert.OperationRender][engine] = f
	}

	// Keep the static registry unchanged. Both views of the optional pair
	// are derived from a single live catalog lookup.
	if _, enabled, err := s.imagePDF(r.Context()); err == nil && enabled {
		for _, byEngine := range []map[string]engineFormats{engines, operations[convert.OperationConvert]} {
			f := byEngine[convert.EngineImage]
			f.Pairs = append(f.Pairs, [2]string{"png", "pdf"})
			byEngine[convert.EngineImage] = f
		}
	}

	for _, target := range s.docParseTargets(r.Context()) {
		for _, view := range []map[string]engineFormats{engines, operations[convert.OperationConvert]} {
			f := view[convert.EngineDocument]
			f.Pairs = append(f.Pairs, [2]string{"pdf", target})
			view[convert.EngineDocument] = f
		}
	}

	// operations is a second, purely additive key in the SAME map literal
	// passed to writeJSON. Key order in this literal has no effect on the
	// wire: json.Encoder sorts map[string]any keys lexicographically, and
	// engines sorts before operations, so engines stays first in the
	// output -- this is exactly the property TestListFormats_EnginesKeyUnchanged's
	// prefix assertion relies on, not an accident of literal order.
	writeJSON(w, http.StatusOK, map[string]any{"engines": engines, "operations": operations})
}
