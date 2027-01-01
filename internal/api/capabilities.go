package api

import (
	"context"
	"net/http"
	"slices"
	"strings"

	"github.com/tileforge/octoconv/internal/convert"
	"github.com/tileforge/octoconv/internal/errcode"
	"github.com/tileforge/octoconv/internal/workerproto"
)

type availabilityCatalog interface {
	FormatOwners(context.Context) ([]workerproto.FormatOwner, error)
}

type formatCapability struct {
	Operation    string `json:"operation"`
	Source       string `json:"from"`
	Target       string `json:"to"`
	Engine       string `json:"engine"`
	State        string `json:"status"`
	WorkerID     string `json:"worker_id,omitempty"`
	CapabilityID string `json:"capability_id,omitempty"`
}

// Keep discovery separate from /formats. An inactive owner is useful in the
// directory but must never expand the upload form's admission policy.
func (s *Server) handleCapabilities(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	catalog, ok := s.catalog.(availabilityCatalog)
	if !ok {
		writeError(w, 404, errcode.NotFound, "catalog unavailable")
		return
	}
	policy, err := s.serverPolicy(r.Context())
	if err != nil {
		writeError(w, 500, errcode.InternalError, "failed to read job settings")
		return
	}
	owners, err := catalog.FormatOwners(r.Context())
	if err != nil {
		writeError(w, 500, errcode.InternalError, "failed to load capabilities")
		return
	}
	manage := s.workers != nil && s.canOperate(r)
	type key struct{ operation, from, to string }
	entries := make(map[key]formatCapability)
	for op, classes := range convert.Default.OperationClasses() {
		for engine, pairs := range classes {
			for _, p := range pairs {
				if engine == convert.EngineCAD && p.To == "glb" {
					continue
				}
				entries[key{op, p.From, p.To}] = formatCapability{Operation: op, Source: p.From, Target: p.To, Engine: engine, State: "unavailable"}
			}
		}
	}
	for _, owner := range owners {
		op, from, to := owner.ClientOperation, owner.Source, owner.Target
		if op == workerproto.FingerprintOperation && !manage {
			continue
		}
		k := key{op, from, to}
		row, known := entries[k]
		valid := known && owner.LegacyOperation == op && owner.LegacyEngine == row.Engine && s.previewBudgetFits(row.Engine)
		// Optional pairs use the same capability checks as resolveJobPair.
		if op == convert.OperationConvert && to == "glb" {
			valid = owner.CapabilityID == "octoconv.convert.cad" && owner.CapabilityVersion == 2 && owner.LegacyOperation == op && owner.LegacyEngine == convert.EngineCAD && s.previewBudgetFits(convert.EngineCAD)
			if valid {
				row.Engine = convert.EngineCAD
			}
		} else if workerproto.IsDataOperation(op) {
			engine := workerproto.DataRoute(op, from, to)
			valid = owner.MatchesDataPair(op, from, to) && s.previewBudgetFits(engine)
			if valid {
				row.Engine = engine
			}
		} else if op == workerproto.DrawingOperation {
			valid = workerproto.DrawingPair(from, to) && owner.MatchesDrawing() && s.previewBudgetFits(convert.EngineCAD)
			if valid {
				row.Engine = convert.EngineCAD
			}
		} else if op == workerproto.RepairOperation {
			valid = workerproto.RepairPair(from, to) && owner.MatchesRepair() && s.previewBudgetFits(convert.EngineCAD)
			if valid {
				row.Engine = convert.EngineCAD
			}
		} else if op == workerproto.CompareOperation {
			valid = owner.MatchesComparePair(from, to) && s.previewBudgetFits(convert.EngineCAD)
		} else if op == workerproto.TemplateOperation {
			valid = workerproto.TemplatePair(from, to) && owner.MatchesTemplate() && s.previewBudgetFits(convert.EngineDocument)
			if valid {
				row.Engine = convert.EngineDocument
			}
		} else if op == convert.OperationPDF {
			valid = workerproto.PDFPair(from, to) && owner.MatchesPDF() && s.previewBudgetFits(convert.EngineDocument)
			if valid {
				row.Engine = convert.EngineDocument
			}
		} else if op == convert.OperationStoryboard {
			valid = workerproto.StoryboardPair(from, to) && owner.MatchesStoryboard() && s.previewBudgetFits(convert.EngineAV)
			if valid {
				row.Engine = convert.EngineAV
			}
		} else if workerproto.DocParsePair(op, from, to) {
			valid = owner.MatchesDocParse() && s.previewBudgetFits(convert.EngineDocument)
			if valid {
				row.Engine = convert.EngineDocument
			}
		} else if workerproto.ImagePDFPair(op, from, to) {
			valid = s.imagePDFAdmission && workerproto.ImageBudgetFits(s.engineTimeouts[convert.EngineImage]) &&
				owner.CapabilityID == workerproto.ImagePDFCapability && owner.CapabilityVersion == 1 && owner.LegacyEngine == "" && owner.LegacyOperation == ""
			if valid {
				row.Engine = convert.EngineImage
			}
		} else if engine := workerproto.PreviewEngine(op, from, to); engine != "" {
			valid = owner.MatchesPreview(engine) && s.previewBudgetFits(engine)
			if valid {
				row.Engine = engine
			}
		}
		if !valid && !manage {
			continue
		}
		if !known {
			row.Operation, row.Source, row.Target = op, from, to
			if row.Engine == "" {
				row.Engine = owner.LegacyEngine
			}
		}
		row.State = "unavailable"
		if valid {
			row.State = owner.State
		}
		if manage {
			row.WorkerID = owner.WorkerID.String()
			row.CapabilityID = owner.CapabilityID
		}
		entries[k] = row
	}
	out := make([]formatCapability, 0, len(entries))
	for _, row := range entries {
		out = append(out, row)
	}
	slices.SortFunc(out, func(a, b formatCapability) int {
		if n := strings.Compare(a.Operation, b.Operation); n != 0 {
			return n
		}
		if n := strings.Compare(a.Source, b.Source); n != 0 {
			return n
		}
		return strings.Compare(a.Target, b.Target)
	})
	previews, err := s.previewPolicy(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, errcode.InternalError, "failed to read gallery settings")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"formats": out, "accept_jobs": policy.AcceptJobs, "gallery": previews.Gallery})
}
