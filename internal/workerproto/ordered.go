package workerproto

import (
	"context"
	"encoding/json"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/tileforge/octoconv/internal/convert"
)

const PDFCapability = "octoconv.pdf.document"

func PDFPair(source, target string) bool {
	return source == "pdf" && (target == "pdf" || target == "zip")
}

func (m Match) MatchesPDF() bool {
	correctOperation := m.ClientOperation == convert.OperationPDF && m.LegacyOperation == convert.OperationPDF
	return correctOperation && m.CapabilityID == PDFCapability && m.CapabilityVersion == 1 && m.LegacyEngine == convert.EngineDocument
}

// OrderedInputs describes one repeated source port. Jobs own the order.
// A legacy engine or an unrecognised manifest cannot independently opt in.
type OrderedInputs struct {
	drawing  bool
	template bool
	Format   string
	Min, Max int
	MaxBytes int64
}

func (m Match) OrderedInputs() (OrderedInputs, bool) {
	return orderedPort(m.CapabilityID, m.CapabilityVersion, m.LegacyEngine)
}
func orderedPort(id string, version int, engine string) (OrderedInputs, bool) {
	if id == DrawingCompareCapability && version == 1 && engine == convert.EngineCAD {
		return OrderedInputs{drawing: true, Min: 2, Max: 2, MaxBytes: 50 << 20}, true
	}
	if id == CompareCapability && version == 1 && engine == convert.EngineCAD {
		return OrderedInputs{Format: "step", Min: 2, Max: 2, MaxBytes: convert.CADMaxSTEPBytes}, true
	}
	if id == TemplateCapability && version == 1 && engine == convert.EngineDocument {
		return OrderedInputs{template: true, Format: "docx", Min: 2, Max: 2 + MaxTemplateImages, MaxBytes: 50 << 20}, true
	}
	if id == PDFCapability && version == 1 && engine == convert.EngineDocument {
		return OrderedInputs{Format: "pdf", Min: 1, Max: convert.MaxPDFInputs, MaxBytes: 100 << 20}, true
	}
	return OrderedInputs{}, false
}

func (p OrderedInputs) accepts(rows []storedJobInput) bool {
	if len(rows) < p.Min || len(rows) > p.Max {
		return false
	}
	if p.drawing {
		if rows[0].Format != "pdf" && rows[0].Format != "dxf" {
			return false
		}
		p.Format = rows[0].Format
	}
	seen := map[string]bool{}
	for i, row := range rows {
		expected := p.FormatAt(i, row.Filename)
		if p.template && i >= 2 {
			if row.Filename == "" || seen[row.Filename] {
				return false
			}
			seen[row.Filename] = true
		}
		if row.Ordinal != i || expected == "" || row.Format != expected || row.Key == "" {
			return false
		}
	}
	return true
}

func (p OrderedInputs) load(ctx context.Context, tx pgx.Tx, id uuid.UUID) ([]storedJobInput, bool, error) {
	rows, err := tx.Query(ctx, `SELECT ordinal, object_key, COALESCE(format,''), COALESCE(filename,'') FROM job_inputs
  WHERE job_id=$1 ORDER BY ordinal LIMIT $2`, id, p.Max+1)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	inputs := make([]storedJobInput, 0, p.Max)
	for rows.Next() {
		var src storedJobInput
		if err := rows.Scan(&src.Ordinal, &src.Key, &src.Format, &src.Filename); err != nil {
			return nil, false, err
		}
		inputs = append(inputs, src)
	}
	if err := rows.Err(); err != nil {
		return nil, false, err
	}
	return inputs, p.accepts(inputs), nil
}

func pdfAssignmentOK(raw, schema []byte, target string, n int) bool {
	if _, err := convert.ParsePDFOptions(raw, target, n); err != nil {
		return false
	}
	params := map[string]any{}
	return json.Unmarshal(raw, &params) == nil && ValidateParameters(schema, params) == nil
}

// A replacement manifest can narrow its parameter schema while jobs are
// queued. Keep the job eligible for a later approval, but let the next pull
// advance beyond the same 32 rows. No slot or attempt has been reserved.
func deferOrderedClaim(ctx context.Context, tx pgx.Tx, id uuid.UUID, capability string) (claimDecision, error) {
	_, err := tx.Exec(ctx, `UPDATE jobs SET not_before=now()+interval '30 seconds'
  WHERE id=$1 AND status='queued' AND capability_id=$2`, id, capability)
	if err != nil {
		return claimDecision{}, err
	}
	return claimDecision{skipID: id}, nil
}
