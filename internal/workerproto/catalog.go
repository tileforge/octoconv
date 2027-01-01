// Package workerproto is the operator-approved worker catalog and the TLS session listener.
package workerproto

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/tileforge/octoconv/internal/convert"
	"github.com/tileforge/octoconv/internal/jobs"
)

// ErrCapabilityConflict is returned when another worker already owns the
// operation, source format, and target format being approved.
var ErrCapabilityConflict = errors.New("capability format already approved")

var capabilityIDPattern = regexp.MustCompile(`^[a-z][a-z0-9]*(\.[a-z][a-z0-9]*)+$`)

var legacyEngines = map[string]struct{}{
	"image": {}, "document": {}, "av": {}, "cad": {}, "archive": {}, "probe": {},
	"html": {}, "audio": {}, "ocr": {}, "pandoc": {}, "tectonic": {},
}

var outputRoles = map[string]struct{}{
	"primary": {}, "report": {}, "preview": {}, "thumbnail": {}, "measurements": {},
}

// Repo is the Postgres catalog and session store.
type Repo struct {
	pool *pgxpool.Pool
	jobs *jobs.Repo
}

// ImagePDFCapability identifies the native PNG-to-PDF worker. It has no
// legacy mapping and must not extend other format pairs.
const ImagePDFCapability = "octoconv.convert.imagepdf"

// ImagePDFPair reports the only supported source and target for this capability.
func ImagePDFPair(op, source, target string) bool {
	return op == convert.OperationConvert && source == "png" && target == "pdf"
}

// Match is one approved operation, source format, and target format.
type Match struct {
	WorkerID          uuid.UUID
	CapabilityID      string
	CapabilityVersion int
	ClientOperation   string
	LegacyOperation   string
	LegacyEngine      string
	ParameterSchema   []byte
}

// CompareResult lists worker ids whose installed manifest bytes differ from the approved row.
type CompareResult struct {
	Mismatched []uuid.UUID
}

// NewRepo returns a catalog repository for the given pool.
func NewRepo(pool *pgxpool.Pool) *Repo {
	return NewRepoWithJobs(pool, jobs.NewRepo(pool))
}

// NewRepoWithJobs shares the configured job observers with revocation.
func NewRepoWithJobs(pool *pgxpool.Pool, jobRepo *jobs.Repo) *Repo {
	return &Repo{pool: pool, jobs: jobRepo}
}

// Approve stores the exact manifest bytes, replacing a previous approval.
func (r *Repo) Approve(ctx context.Context, workerID uuid.UUID, fileBytes []byte) error {
	return r.approve(ctx, workerID, fileBytes, false)
}

// ApproveInitial provisions a new identity. A repeated bootstrap can confirm
// an existing approval but must never replace operator decisions.
func (r *Repo) ApproveInitial(ctx context.Context, workerID uuid.UUID, fileBytes []byte) error {
	return r.approve(ctx, workerID, fileBytes, true)
}

func (r *Repo) approve(ctx context.Context, workerID uuid.UUID, fileBytes []byte, initial bool) error {
	if workerID == uuid.Nil {
		return errors.New("approve manifest: worker id is required")
	}
	parsed, err := parseManifest(fileBytes)
	if err != nil {
		return err
	}
	sum := sha256.Sum256(fileBytes)
	digest := hex.EncodeToString(sum[:])
	return pgx.BeginFunc(ctx, r.pool, func(tx pgx.Tx) error {
		if initial {
			tag, err := tx.Exec(ctx, `INSERT INTO worker_identities (worker_id, manifest_sha256, manifest_bytes)
				VALUES ($1, $2, $3) ON CONFLICT (worker_id) DO NOTHING`, workerID, digest, fileBytes)
			if err != nil {
				return fmt.Errorf("insert identity: %w", err)
			}
			if tag.RowsAffected() == 0 {
				var matches bool
				err = tx.QueryRow(ctx, `SELECT EXISTS(
					SELECT FROM worker_identities i JOIN worker_capabilities c USING(worker_id)
					WHERE i.worker_id = $1 AND i.manifest_sha256 = $2 AND i.manifest_bytes = $3
					  AND c.id = $4 AND c.version = $5
				)`, workerID, digest, fileBytes, parsed.id, parsed.version).Scan(&matches)
				if err != nil {
					return err
				}
				if !matches {
					return fmt.Errorf("worker %s: existing approval differs from bundled manifest", workerID)
				}
				return nil
			}
		} else {
			if _, err := tx.Exec(ctx, `
				INSERT INTO worker_identities (worker_id, manifest_sha256, manifest_bytes)
			VALUES ($1, $2, $3)
			ON CONFLICT (worker_id) DO UPDATE
			SET manifest_sha256 = EXCLUDED.manifest_sha256,
			    manifest_bytes = EXCLUDED.manifest_bytes,
			    approved_at = now()`,
				workerID, digest, fileBytes); err != nil {
				return fmt.Errorf("upsert identity: %w", err)
			}
			if _, err := tx.Exec(ctx, `
			DELETE FROM worker_capability_ports
			WHERE (capability_id, capability_version) IN (
				SELECT id, version FROM worker_capabilities WHERE worker_id = $1
			)`, workerID); err != nil {
				return fmt.Errorf("delete ports: %w", err)
			}
			if _, err := tx.Exec(ctx, `
			DELETE FROM worker_capability_formats
			WHERE (capability_id, capability_version) IN (
				SELECT id, version FROM worker_capabilities WHERE worker_id = $1
			)`, workerID); err != nil {
				return fmt.Errorf("delete formats: %w", err)
			}
			if _, err := tx.Exec(ctx, `DELETE FROM worker_capabilities WHERE worker_id = $1`, workerID); err != nil {
				return fmt.Errorf("delete capability: %w", err)
			}
		}
		var legacyOp, legacyEngine any
		if parsed.hasLegacy {
			legacyOp = parsed.legacyOp
			legacyEngine = parsed.legacyEngine
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO worker_capabilities (
				id, version, worker_id, client_operation, legacy_operation, legacy_engine, parameter_schema
			) VALUES ($1, $2, $3, $4, $5, $6, $7::jsonb)`,
			parsed.id, parsed.version, workerID, parsed.clientOperation, legacyOp, legacyEngine, string(parsed.schema),
		); err != nil {
			return fmt.Errorf("insert capability: %w", err)
		}
		for _, format := range parsed.formats {
			if _, err := tx.Exec(ctx, `
				INSERT INTO worker_capability_formats (
					capability_id, capability_version, source_format, target_format, client_operation
				) VALUES ($1, $2, $3, $4, $5)`,
				parsed.id, parsed.version, format.source, format.target, parsed.clientOperation,
			); err != nil {
				if isFormatConflict(err) {
					return fmt.Errorf("approve format: %w", ErrCapabilityConflict)
				}
				return fmt.Errorf("insert format: %w", err)
			}
		}
		for _, port := range parsed.ports {
			if _, err := tx.Exec(ctx, `
				INSERT INTO worker_capability_ports (
					capability_id, capability_version, direction, role, min_count, max_count, ordinal
				) VALUES ($1, $2, $3, $4, $5, $6, $7)`,
				parsed.id, parsed.version, port.direction, port.role, port.min, port.max, port.ordinal,
			); err != nil {
				return fmt.Errorf("insert port: %w", err)
			}
		}
		return nil
	})
}

// SetDispatch changes routing without granting trust or reversing revocation.
func (r *Repo) SetDispatch(ctx context.Context, id uuid.UUID, enabled bool) error {
	_, err := r.pool.Exec(ctx, `UPDATE worker_identities SET dispatch_enabled=$2
        WHERE worker_id=$1 AND dispatch_enabled IS DISTINCT FROM $2`, id, enabled)
	return err
}

// Lookup returns the single approved match for an operation and format pair.
func (r *Repo) Lookup(ctx context.Context, operation, source, target string) (Match, bool, error) {
	source = convert.NormalizeFormat(source)
	target = convert.NormalizeFormat(target)
	var match Match
	var legacyOp, legacyEngine *string
	err := r.pool.QueryRow(ctx, `
		SELECT c.worker_id, c.id, c.version, c.client_operation,
		       c.legacy_operation, c.legacy_engine, c.parameter_schema
		FROM worker_capability_formats f
		JOIN worker_capabilities c
		  ON c.id = f.capability_id AND c.version = f.capability_version
		JOIN worker_identities i ON i.worker_id = c.worker_id AND i.revoked_at IS NULL AND i.dispatch_enabled AND NOT i.operator_paused AND NOT i.installer_paused
		WHERE f.client_operation = $1 AND f.source_format = $2 AND f.target_format = $3 AND `+OptionalReadySQL,
		operation, source, target,
	).Scan(
		&match.WorkerID,
		&match.CapabilityID,
		&match.CapabilityVersion,
		&match.ClientOperation,
		&legacyOp,
		&legacyEngine,
		&match.ParameterSchema,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return Match{}, false, nil
	}
	if err != nil {
		return Match{}, false, fmt.Errorf("lookup capability: %w", err)
	}
	if legacyOp != nil {
		match.LegacyOperation = *legacyOp
	}
	if legacyEngine != nil {
		match.LegacyEngine = *legacyEngine
	}
	return match, true, nil
}

// AccountingKey returns the legacy engine string, or the capability id when there is no legacy engine.
func AccountingKey(legacyEngine, capabilityID string) string {
	if legacyEngine != "" {
		return legacyEngine
	}
	return capabilityID
}

// ValidateParameters checks instance against a parameter schema.
func ValidateParameters(schema []byte, instance any) error {
	resolved, err := resolveParameterSchema(schema)
	if err != nil {
		return fmt.Errorf("validate parameters: %w", err)
	}
	if err := resolved.Validate(instance); err != nil {
		return fmt.Errorf("validate parameters: %w", err)
	}
	return nil
}

// CompareInstalled hashes manifest files under dir and does not insert or update catalog rows.
func (r *Repo) CompareInstalled(ctx context.Context, dir string) (CompareResult, error) {
	root := filepath.Clean(dir)
	resolvedRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		return CompareResult{}, fmt.Errorf("read manifest dir: %w", err)
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		return CompareResult{}, fmt.Errorf("read manifest dir: %w", err)
	}
	result := CompareResult{Mismatched: []uuid.UUID{}}
	for _, entry := range entries {
		name := entry.Name()
		id, err := uuid.Parse(name)
		if err != nil || id.String() != name {
			return CompareResult{}, errors.New("manifest dir: invalid child")
		}
		child := filepath.Join(root, name, "manifest.json")
		cleanChild := filepath.Clean(child)
		rel, err := filepath.Rel(root, cleanChild)
		if err != nil || !filepath.IsLocal(rel) {
			return CompareResult{}, errors.New("manifest dir: path escapes")
		}
		resolved, err := filepath.EvalSymlinks(cleanChild)
		if err != nil {
			return CompareResult{}, fmt.Errorf("read manifest: %w", err)
		}
		resolvedRel, err := filepath.Rel(resolvedRoot, resolved)
		if err != nil || !filepath.IsLocal(resolvedRel) {
			return CompareResult{}, errors.New("manifest dir: path escapes")
		}
		body, err := os.ReadFile(resolved)
		if err != nil {
			return CompareResult{}, fmt.Errorf("read manifest: %w", err)
		}
		sum := sha256.Sum256(body)
		digest := hex.EncodeToString(sum[:])
		var stored string
		err = r.pool.QueryRow(ctx, `
			SELECT manifest_sha256 FROM worker_identities WHERE worker_id = $1`, id).Scan(&stored)
		if errors.Is(err, pgx.ErrNoRows) {
			continue
		}
		if err != nil {
			return CompareResult{}, fmt.Errorf("read identity: %w", err)
		}
		if stored != digest {
			result.Mismatched = append(result.Mismatched, id)
		}
	}
	return result, nil
}

type parsedManifest struct {
	id              string
	version         int
	clientOperation string
	hasLegacy       bool
	legacyOp        string
	legacyEngine    string
	schema          json.RawMessage
	formats         []storedFormat
	ports           []storedPort
}

type storedPort struct {
	direction string
	role      string
	min       int
	max       int
	ordinal   int
}

type storedFormat struct {
	source string
	target string
}

type manifestDoc struct {
	Capabilities []capabilityDoc `json:"capabilities"`
	Extensions   json.RawMessage `json:"extensions"`
}

type capabilityDoc struct {
	ID              string          `json:"id"`
	Version         json.Number     `json:"version"`
	Legacy          *legacyDoc      `json:"legacy"`
	ClientOperation string          `json:"client_operation"`
	Inputs          []portDoc       `json:"inputs"`
	Outputs         []portDoc       `json:"outputs"`
	ParameterSchema json.RawMessage `json:"parameter_schema"`
	Formats         []formatDoc     `json:"formats"`
}

type legacyDoc struct {
	Operation string `json:"operation"`
	Engine    string `json:"engine"`
}

type portDoc struct {
	Role string      `json:"role"`
	Min  json.Number `json:"min"`
	Max  json.Number `json:"max"`
}

type formatDoc struct {
	From string `json:"from"`
	To   string `json:"to"`
}

func parseManifest(fileBytes []byte) (parsedManifest, error) {
	dec := json.NewDecoder(bytes.NewReader(fileBytes))
	dec.UseNumber()
	dec.DisallowUnknownFields()
	var doc manifestDoc
	if err := dec.Decode(&doc); err != nil {
		return parsedManifest{}, fmt.Errorf("approve manifest: %w", err)
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		return parsedManifest{}, errors.New("approve manifest: trailing data")
	}
	if !extensionsObject(doc.Extensions) {
		return parsedManifest{}, errors.New("approve manifest: extensions")
	}
	if len(doc.Capabilities) != 1 {
		return parsedManifest{}, errors.New("approve manifest: capabilities")
	}
	cap := doc.Capabilities[0]
	version, kind := integerToken(cap.Version)
	if kind != numOK || version < 1 || version > 1<<31-1 {
		return parsedManifest{}, errors.New("approve manifest: version")
	}
	if len(cap.ID) == 0 || len(cap.ID) > 128 || !capabilityIDPattern.MatchString(cap.ID) {
		return parsedManifest{}, errors.New("approve manifest: capability id")
	}
	if cap.ClientOperation == "" {
		return parsedManifest{}, errors.New("approve manifest: client operation")
	}
	if err := validatePorts(cap.Inputs, true); err != nil {
		return parsedManifest{}, err
	}
	if err := validatePorts(cap.Outputs, false); err != nil {
		return parsedManifest{}, err
	}
	inputs, err := collectPorts("input", cap.Inputs)
	if err != nil {
		return parsedManifest{}, err
	}
	outputs, err := collectPorts("output", cap.Outputs)
	if err != nil {
		return parsedManifest{}, err
	}
	schema, err := resolveParameterSchema(cap.ParameterSchema)
	if err != nil {
		return parsedManifest{}, fmt.Errorf("approve parameter schema: %w", err)
	}
	if len(cap.Formats) == 0 {
		return parsedManifest{}, errors.New("approve manifest: formats")
	}
	parsed := parsedManifest{
		id:              cap.ID,
		version:         int(version),
		clientOperation: cap.ClientOperation,
		schema:          append(json.RawMessage(nil), cap.ParameterSchema...),
	}
	if cap.Legacy != nil {
		if cap.Legacy.Operation == "" {
			return parsedManifest{}, errors.New("approve manifest: legacy operation")
		}
		if _, ok := legacyEngines[cap.Legacy.Engine]; !ok {
			return parsedManifest{}, errors.New("approve manifest: legacy engine")
		}
		parsed.hasLegacy = true
		parsed.legacyOp = cap.Legacy.Operation
		parsed.legacyEngine = cap.Legacy.Engine
	}
	data := IsDataCapability(parsed.id)
	if data || IsDataOperation(parsed.clientOperation) || IsDataOperation(parsed.legacyOp) {
		match := Match{CapabilityID: parsed.id, CapabilityVersion: parsed.version, ClientOperation: parsed.clientOperation, LegacyOperation: parsed.legacyOp, LegacyEngine: parsed.legacyEngine}
		if !match.MatchesData(parsed.clientOperation) || len(inputs) != 1 || inputs[0].role != "source" || inputs[0].min != 1 || inputs[0].max != 1 ||
			len(outputs) != 1 || outputs[0].role != "primary" || outputs[0].min != 1 || outputs[0].max != 1 ||
			len(cap.Formats) != dataFormatCount(parsed.clientOperation, parsed.legacyEngine) || schema.Validate(map[string]any{}) != nil {
			return parsedManifest{}, errors.New("approve manifest: invalid data operation")
		}
		examples := []map[string]any{{"language": "rus+eng"}, {"language": "eng+rus"}, {"language": "rus"}, {"language": "eng"}}
		if parsed.clientOperation == FingerprintOperation {
			if !fingerprintSchema(parsed.schema) {
				return parsedManifest{}, errors.New("approve manifest: fingerprint accepts no parameters")
			}
			examples = nil
		} else if parsed.clientOperation == OptimizeOperation {
			examples = []map[string]any{{"mode": "lossless"}, {"mode": "lossy"}}
			if parsed.legacyEngine == convert.EngineAV {
				for _, level := range []string{"light", "balanced", "strong"} {
					examples = append(examples, map[string]any{"mode": "lossy", "level": level})
				}
			}
			if parsed.legacyEngine == convert.EngineImage {
				examples = append(examples, map[string]any{"mode": "lossy", "quality": 1.0}, map[string]any{"mode": "lossy", "quality": 100.0})
			}
		} else if parsed.clientOperation == CutoutOperation {
			examples = []map[string]any{{"background": "transparent"}, {"background": "white"}, {"background": "#07Ab69"}}
		} else if parsed.clientOperation == DiagramOperation {
			examples = []map[string]any{{"background": "white"}, {"background": "transparent"}, {"scale": 1.0}, {"scale": 2.0}, {"scale": 3.0}}
		} else if parsed.clientOperation == TabularOperation {
			examples = []map[string]any{{"sheet": "Data", "delimiter": "comma"}, {"delimiter": "semicolon"}, {"delimiter": "tab"}}
		}
		for _, example := range examples {
			if schema.Validate(example) != nil {
				return parsedManifest{}, errors.New("approve manifest: invalid data options")
			}
		}
	}
	drawing := parsed.id == DrawingCapability
	if drawing || parsed.clientOperation == DrawingOperation || parsed.legacyOp == DrawingOperation {
		match := Match{CapabilityID: parsed.id, CapabilityVersion: parsed.version, ClientOperation: parsed.clientOperation, LegacyOperation: parsed.legacyOp, LegacyEngine: parsed.legacyEngine}
		if !match.MatchesDrawing() || len(inputs) != 1 || inputs[0].role != "source" || inputs[0].min != 1 || inputs[0].max != 1 ||
			len(outputs) != 2 || outputs[0].role != "primary" || outputs[1].role != "report" ||
			outputs[0].min != 1 || outputs[0].max != 1 || outputs[1].min != 1 || outputs[1].max != 1 ||
			len(cap.Formats) != 6 || schema.Validate(map[string]any{}) != nil ||
			schema.Validate(map[string]any{"sheet": "a3", "projection": "first_angle", "hidden_lines": false}) != nil ||
			schema.Validate(map[string]any{"sheet": "a4", "projection": "third_angle", "hidden_lines": true, "assume_unit": "inch"}) != nil {
			return parsedManifest{}, errors.New("approve manifest: invalid CAD drawing capability")
		}
	}
	repair := parsed.id == RepairCapability
	if repair || parsed.clientOperation == RepairOperation || parsed.legacyOp == RepairOperation {
		match := Match{CapabilityID: parsed.id, CapabilityVersion: parsed.version, ClientOperation: parsed.clientOperation, LegacyOperation: parsed.legacyOp, LegacyEngine: parsed.legacyEngine}
		if !match.MatchesRepair() || len(inputs) != 1 || inputs[0].role != "source" || inputs[0].min != 1 || inputs[0].max != 1 ||
			len(outputs) != 2 || outputs[0].role != "primary" || outputs[1].role != "report" ||
			outputs[0].min != 1 || outputs[0].max != 1 || outputs[1].min != 1 || outputs[1].max != 1 ||
			len(cap.Formats) != 1 || schema.Validate(map[string]any{}) != nil ||
			schema.Validate(map[string]any{"fill_holes": true}) != nil || schema.Validate(map[string]any{"fill_holes": false}) != nil {
			return parsedManifest{}, errors.New("approve manifest: invalid CAD repair capability")
		}
	}
	compare := IsCompareCapability(parsed.id)
	if compare || parsed.clientOperation == CompareOperation || parsed.legacyOp == CompareOperation {
		match := Match{CapabilityID: parsed.id, CapabilityVersion: parsed.version, ClientOperation: parsed.clientOperation, LegacyEngine: parsed.legacyEngine, LegacyOperation: parsed.legacyOp}
		policy, ok := match.OrderedInputs()
		formatCount := 1
		if parsed.id == DrawingCompareCapability {
			formatCount = 2
			if schema.Validate(map[string]any{"page": float64(1), "revision_page": float64(2)}) != nil {
				return parsedManifest{}, errors.New("approve manifest: invalid drawing page options")
			}
		}
		if !ok || !match.MatchesCompare() || len(inputs) != 1 || inputs[0].min != policy.Min || inputs[0].max != policy.Max || len(outputs) != 3 || len(cap.Formats) != formatCount ||
			schema.Validate(map[string]any{}) != nil || schema.Validate(map[string]any{"align": true}) != nil || schema.Validate(map[string]any{"align": false}) != nil {
			return parsedManifest{}, errors.New("approve manifest: invalid CAD comparison capability")
		}
		for i, port := range outputs {
			if port.role != [3]string{"primary", "report", "preview"}[i] || port.min != 1 || port.max != 1 {
				return parsedManifest{}, errors.New("approve manifest: invalid CAD comparison outputs")
			}
		}
	}
	template := parsed.id == TemplateCapability
	if template || parsed.clientOperation == TemplateOperation || parsed.legacyOp == TemplateOperation {
		match := Match{CapabilityID: parsed.id, CapabilityVersion: parsed.version, ClientOperation: parsed.clientOperation,
			LegacyEngine: parsed.legacyEngine, LegacyOperation: parsed.legacyOp}
		policy, ok := match.OrderedInputs()
		validIn := len(inputs) == 1 && inputs[0].min == policy.Min && inputs[0].max == policy.Max
		validOut := len(outputs) == 1 && outputs[0].role == "primary" && outputs[0].min == 1 && outputs[0].max == 1
		if !ok || !match.MatchesTemplate() || !validIn || !validOut || len(cap.Formats) != 2 || schema.Validate(map[string]any{}) != nil {
			return parsedManifest{}, errors.New("approve manifest: invalid template capability")
		}
	}
	pdf := parsed.id == PDFCapability
	if pdf || parsed.clientOperation == convert.OperationPDF || parsed.legacyOp == convert.OperationPDF {
		match := Match{CapabilityID: parsed.id, CapabilityVersion: parsed.version, ClientOperation: parsed.clientOperation,
			LegacyEngine: parsed.legacyEngine, LegacyOperation: parsed.legacyOp}
		policy, ok := match.OrderedInputs()
		validInput := len(inputs) == 1 && inputs[0].min == policy.Min && inputs[0].max == policy.Max
		validOutput := len(outputs) == 1 && outputs[0].role == "primary" && outputs[0].min == 1 && outputs[0].max == 1
		if !match.MatchesPDF() || !ok || !validInput || !validOutput || len(cap.Formats) != 2 {
			return parsedManifest{}, errors.New("approve manifest: invalid PDF tools capability")
		}
		for _, params := range []map[string]any{
			{"action": "merge"}, {"action": "extract", "pages": "1,3-4"}, {"action": "split"}, {"action": "rotate", "angle": float64(90)},
		} {
			if schema.Validate(params) != nil {
				return parsedManifest{}, errors.New("approve manifest: invalid PDF tools schema")
			}
		}
	}
	storyboard := parsed.id == StoryboardCapability
	if storyboard || parsed.clientOperation == convert.OperationStoryboard || parsed.legacyOp == convert.OperationStoryboard {
		match := Match{CapabilityID: parsed.id, CapabilityVersion: parsed.version, ClientOperation: parsed.clientOperation, LegacyEngine: parsed.legacyEngine, LegacyOperation: parsed.legacyOp}
		if !match.MatchesStoryboard() || len(cap.Formats) != 15 ||
			len(inputs) != 1 || inputs[0].min != 1 || inputs[0].max != 1 ||
			len(outputs) != 1 || outputs[0].role != "primary" || outputs[0].min != 1 || outputs[0].max != 1 ||
			schema.Validate(map[string]any{}) != nil {
			return parsedManifest{}, errors.New("approve manifest: invalid storyboard capability")
		}
	}
	preview := previewCapability(parsed.id)
	if preview {
		match := Match{CapabilityID: parsed.id, CapabilityVersion: parsed.version, ClientOperation: parsed.clientOperation, LegacyEngine: parsed.legacyEngine, LegacyOperation: parsed.legacyOp}
		maxInputs := 1
		if parsed.legacyEngine == convert.EngineTectonic {
			maxInputs = 32
		}
		if !match.MatchesPreview(parsed.legacyEngine) || len(inputs) != 1 || inputs[0].min != 1 || inputs[0].max != maxInputs ||
			len(outputs) != 1 || outputs[0].role != "primary" || outputs[0].min != 1 || outputs[0].max != 1 || schema.Validate(map[string]any{}) != nil {
			return parsedManifest{}, errors.New("approve manifest: invalid preview capability")
		}
	}
	seen := make(map[string]struct{}, len(cap.Formats))
	for _, format := range cap.Formats {
		source := convert.NormalizeFormat(format.From)
		target := convert.NormalizeFormat(format.To)
		if source == "" || target == "" {
			return parsedManifest{}, errors.New("approve manifest: format")
		}
		key := source + "\x00" + target
		if _, ok := seen[key]; ok {
			return parsedManifest{}, errors.New("approve manifest: duplicate format")
		}
		seen[key] = struct{}{}
		if DocParsePair(parsed.clientOperation, source, target) != (parsed.id == DocParseCapability) {
			return parsedManifest{}, errors.New("approve manifest: invalid DocParse pair")
		}
		if !compare && target == "glb" && (parsed.id != "octoconv.convert.cad" || parsed.version != 2 || parsed.legacyOp != convert.OperationConvert || parsed.clientOperation != convert.OperationConvert || parsed.legacyEngine != convert.EngineCAD) {
			return parsedManifest{}, errors.New("approve manifest: invalid CAD model capability")
		}
		if data {
			if DataRoute(parsed.clientOperation, source, target) != parsed.legacyEngine {
				return parsedManifest{}, errors.New("approve manifest: invalid data operation pair")
			}
		} else if drawing {
			if !DrawingPair(source, target) {
				return parsedManifest{}, errors.New("approve manifest: invalid CAD drawing pair")
			}
		} else if repair {
			if !RepairPair(source, target) {
				return parsedManifest{}, errors.New("approve manifest: invalid CAD repair pair")
			}
		} else if compare {
			if !compareRoute(parsed.id, source, target) {
				return parsedManifest{}, errors.New("approve manifest: invalid CAD comparison pair")
			}
		} else if template {
			if !TemplatePair(source, target) {
				return parsedManifest{}, errors.New("approve manifest: invalid template pair")
			}
		} else if pdf {
			if !PDFPair(source, target) {
				return parsedManifest{}, errors.New("approve manifest: invalid PDF tools pair")
			}
		} else if storyboard {
			if !StoryboardPair(source, target) {
				return parsedManifest{}, errors.New("approve manifest: invalid storyboard pair")
			}
		} else if preview {
			if PreviewEngine(parsed.clientOperation, source, target) != parsed.legacyEngine {
				return parsedManifest{}, errors.New("approve manifest: invalid preview capability")
			}
		} else if parsed.hasLegacy {
			engine, ok := convert.Default.EngineForOp(parsed.legacyOp, format.From, format.To)
			if !ok || engine != parsed.legacyEngine {
				return parsedManifest{}, errors.New("approve manifest: legacy pair")
			}
		}
		parsed.formats = append(parsed.formats, storedFormat{source: source, target: target})
	}
	if parsed.id == AntivirusCapability || parsed.clientOperation == "scan" || parsed.legacyOp == "scan" {
		if err := validateAntivirus(parsed); err != nil {
			return parsedManifest{}, err
		}
		inputOK := len(inputs) == 1 && inputs[0].min == 1 && inputs[0].max == 1
		outputOK := len(outputs) == 1 && outputs[0].role == "primary" && outputs[0].min == 1 && outputs[0].max == 1
		if !inputOK || !outputOK {
			return parsedManifest{}, errors.New("approve manifest: antivirus ports")
		}
	}
	if parsed.id == DocParseCapability {
		if parsed.version != 1 || parsed.hasLegacy || len(parsed.formats) != 2 ||
			len(inputs) != 1 || inputs[0].role != "source" || inputs[0].min != 1 || inputs[0].max != 1 ||
			len(outputs) != 1 || outputs[0].role != "primary" || outputs[0].min != 1 || outputs[0].max != 1 ||
			schema.Validate(map[string]any{}) != nil {
			return parsedManifest{}, errors.New("approve manifest: invalid DocParse capability")
		}
	}
	if parsed.id == ImagePDFCapability {
		if parsed.version != 1 || parsed.hasLegacy || len(parsed.formats) != 1 ||
			!ImagePDFPair(parsed.clientOperation, parsed.formats[0].source, parsed.formats[0].target) ||
			len(inputs) != 1 || inputs[0].min != 1 || inputs[0].max != 1 ||
			len(outputs) != 1 || outputs[0].role != "primary" || outputs[0].min != 1 || outputs[0].max != 1 {
			return parsedManifest{}, errors.New("approve manifest: invalid ImagePDF capability")
		}
	}
	parsed.ports = append(inputs, outputs...)
	return parsed, nil
}

func collectPorts(direction string, ports []portDoc) ([]storedPort, error) {
	out := make([]storedPort, 0, len(ports))
	for i, port := range ports {
		min, minKind := integerToken(port.Min)
		max, maxKind := integerToken(port.Max)
		if minKind != numOK || maxKind != numOK {
			return nil, errors.New("approve manifest: port count")
		}
		out = append(out, storedPort{
			direction: direction,
			role:      port.Role,
			min:       int(min),
			max:       int(max),
			ordinal:   i,
		})
	}
	return out, nil
}

func validatePorts(ports []portDoc, inputs bool) error {
	if len(ports) == 0 {
		return errors.New("approve manifest: ports")
	}
	for _, port := range ports {
		if inputs {
			if port.Role != "source" {
				return errors.New("approve manifest: input role")
			}
		} else if _, ok := outputRoles[port.Role]; !ok {
			return errors.New("approve manifest: output role")
		}
		min, minKind := integerToken(port.Min)
		max, maxKind := integerToken(port.Max)
		if minKind != numOK || maxKind != numOK || min < 0 || max < 0 {
			return errors.New("approve manifest: port count")
		}
	}
	return nil
}

func resolveParameterSchema(raw []byte) (*jsonschema.Resolved, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return nil, errors.New("parameter schema must be an object")
	}
	var schema jsonschema.Schema
	if err := json.Unmarshal(trimmed, &schema); err != nil {
		return nil, err
	}
	return schema.Resolve(nil)
}

func isFormatConflict(err error) bool {
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "23505" {
		return false
	}
	return pgErr.TableName == "worker_capability_formats" && pgErr.ConstraintName != "worker_capability_formats_pkey"
}
