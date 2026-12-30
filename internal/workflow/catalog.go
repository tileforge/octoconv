package workflow

import (
	"context"
	"encoding/json"
	"time"

	"github.com/google/uuid"

	"github.com/tileforge/octoconv/internal/convert"
	"github.com/tileforge/octoconv/internal/workerproto"
)

type Transition struct {
	Source string `json:"source_format"`
	Target string `json:"target_format"`
}

type Option struct {
	Transition
	Capability    string `json:"capability_id"`
	Version       int    `json:"capability_version"`
	Engine        string `json:"engine"`
	Operation     string `json:"operation"`
	BudgetSeconds int64  `json:"budget_seconds"`
}

// GrantedDefinition omits client grants, capability identifiers and parameters.
type GrantedDefinition struct {
	Name          string       `json:"name"`
	Version       int          `json:"version"`
	Steps         []Transition `json:"steps"`
	Available     bool         `json:"available"`
	BudgetSeconds int64        `json:"budget_seconds"`
}

// Keep the effective step duration identical in discovery and admission.
// Direct document and storyboard jobs use the 120 s fallback for nonpositive timeouts.
func stepBudget(id, engine string, budgets map[string]time.Duration) (time.Duration, bool) {
	budget, ok := budgets[engine]
	if (id == workerproto.DocParseCapability || id == workerproto.StoryboardCapability) && ok && budget <= 0 {
		budget = 120 * time.Second
	}
	return budget, ok
}

// Both publication and discovery use the same engine admission rules.
func stepEngine(id string, version int, legacy *string, operation, source, target string, budgets map[string]time.Duration) (string, bool) {
	// Workflow jobs currently carry operation=convert. Do not offer steps
	// that the standalone data workers cannot claim.
	if id == workerproto.CutoutCapability || id == workerproto.DiagramCapability || id == workerproto.TabularCapability || id == workerproto.SearchableCapability || workerproto.DataEngine(operation) != "" {
		return "", false
	}
	if id == workerproto.DocParseCapability || workerproto.DocParsePair(operation, source, target) {
		budget, ok := stepBudget(id, convert.EngineDocument, budgets)
		valid := ok && budget > 0 && budget <= time.Duration(workerproto.FileLinkMaxTTLSeconds)*time.Second &&
			legacy == nil && id == workerproto.DocParseCapability && version == 1 &&
			workerproto.DocParsePair(operation, source, target)
		return convert.EngineDocument, valid
	}
	if id == workerproto.StoryboardCapability || operation == convert.OperationStoryboard {
		budget, ok := stepBudget(id, convert.EngineAV, budgets)
		valid := ok && budget > 0 && budget <= time.Duration(workerproto.FileLinkMaxTTLSeconds)*time.Second &&
			legacy != nil && *legacy == convert.EngineAV && id == workerproto.StoryboardCapability && version == 1 &&
			operation == convert.OperationStoryboard && workerproto.StoryboardPair(source, target)
		return convert.EngineAV, valid
	}
	if id == imagepdfCapability {
		if legacy != nil || version != 1 || !workerproto.ImagePDFPair(operation, source, target) {
			return "", false
		}
		image := convert.EngineImage
		legacy = &image
	}
	if legacy == nil || *legacy == "" {
		return "", false
	}
	budget, ok := budgets[*legacy]
	return *legacy, ok && (*legacy != convert.EngineImage || workerproto.ImageBudgetFits(budget))
}

// Catalog reads the currently enabled one-file pairs in a single snapshot.
// DocParse requires a current session. Admission rechecks the exact
// format pair, capability version and ports before creating a job.
func (s *Store) Catalog(ctx context.Context, budgets map[string]time.Duration, allowImagePDF bool) ([]Option, error) {
	rows, err := s.pool.Query(ctx, `WITH single_file AS (
 SELECT capability_id,capability_version
 FROM worker_capability_ports
 GROUP BY capability_id,capability_version
 HAVING count(*)=2 AND bool_and(min_count=1 AND max_count=1)
 AND count(*) FILTER (WHERE direction='input' AND role='source')=1
 AND count(*) FILTER (WHERE direction='output' AND role='primary')=1
 )
 SELECT c.id,c.version,c.legacy_engine,c.client_operation,c.parameter_schema,
        jsonb_agg(jsonb_build_array(f.source_format,f.target_format)
                  ORDER BY f.source_format,f.target_format)
 FROM single_file p JOIN worker_capabilities c ON c.id=p.capability_id AND c.version=p.capability_version
 JOIN worker_identities i USING(worker_id)
 JOIN worker_capability_formats f ON f.capability_id=c.id AND f.capability_version=c.version
 WHERE i.revoked_at IS NULL AND i.dispatch_enabled AND NOT i.operator_paused AND NOT i.installer_paused
 AND `+workerproto.OptionalReadySQL+`
 GROUP BY c.id,c.version ORDER BY c.id,c.version`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Option{}
	for rows.Next() {
		var id, operation string
		var version int
		var legacy *string
		var schema []byte
		var pairs [][2]string
		if err := rows.Scan(&id, &version, &legacy, &operation, &schema, &pairs); err != nil {
			return nil, err
		}
		if (id == imagepdfCapability && !allowImagePDF) || validateEmptyParameters(schema) != nil {
			continue
		}
		for _, p := range pairs {
			engine, ok := stepEngine(id, version, legacy, operation, p[0], p[1], budgets)
			if !ok {
				continue
			}
			budget, _ := stepBudget(id, engine, budgets)
			seconds := int64(budget / time.Second)
			if budget%time.Second > 0 {
				seconds++
			}
			out = append(out, Option{Transition: Transition{Source: p[0], Target: p[1]}, Capability: id, Version: version, Operation: operation, Engine: engine, BudgetSeconds: seconds})
		}
	}
	return out, rows.Err()
}

// Granted starts with the authenticated client's grants. Never expose the
// operator list or silently substitute another version of a paused capability.
func (s *Store) Granted(ctx context.Context, client uuid.UUID, budgets map[string]time.Duration, allowImagePDF bool) ([]GrantedDefinition, error) {
	options, err := s.Catalog(ctx, budgets, allowImagePDF)
	if err != nil {
		return nil, err
	}
	type key struct {
		capability string
		version    int
		pair       Transition
	}
	active := make(map[key]int64, len(options))
	for _, o := range options {
		active[key{o.Capability, o.Version, o.Transition}] = o.BudgetSeconds
	}
	rows, err := s.pool.Query(ctx, `SELECT d.name,d.version,d.document FROM workflow_grants g
 JOIN workflow_definitions d USING(name,version) WHERE g.client_id=$1
 ORDER BY d.name,d.version DESC`, client)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []GrantedDefinition{}
	for rows.Next() {
		var item GrantedDefinition
		var raw []byte
		if err := rows.Scan(&item.Name, &item.Version, &raw); err != nil {
			return nil, err
		}
		var doc storedDocument
		if err := json.Unmarshal(raw, &doc); err != nil {
			return nil, err
		}
		item.Available = true
		for _, step := range doc.Steps {
			pair := Transition{step.SourceFormat, step.TargetFormat}
			item.Steps = append(item.Steps, pair)
			seconds, found := active[key{step.CapabilityID, step.CapabilityVersion, pair}]
			if !found {
				item.Available = false
			}
			item.BudgetSeconds += seconds
		}
		if !item.Available {
			item.BudgetSeconds = 0
		}
		out = append(out, item)
	}
	return out, rows.Err()
}
