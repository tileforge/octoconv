package workerproto

import (
	"context"
	"fmt"

	"github.com/tileforge/octoconv/internal/convert"
)

// QueueCounts is the current demand for a protocol engine.
type QueueCounts struct {
	Pending, Active, Retry int
}

// ProtocolBacklog uses one snapshot of the in-flight jobs. ImagePDF runs
// independently of the image scaler, despite sharing the legacy engine.
func (r *Repo) ProtocolBacklog(ctx context.Context) (map[string]QueueCounts, error) {
	rows, err := r.pool.Query(ctx, `
		SELECT CASE WHEN engine = 'image' AND capability_id = $1
		            THEN 'imagepdf' WHEN engine = 'document' AND capability_id = $2
		            THEN 'docparse' ELSE engine END, `+protocolCounts+`
		GROUP BY 1`, ImagePDFCapability, DocParseCapability)
	if err != nil {
		return nil, fmt.Errorf("protocol backlog: %w", err)
	}
	defer rows.Close()

	counts := map[string]QueueCounts{"imagepdf": {}, "docparse": {}}
	for _, engine := range convert.AllEngines() {
		counts[engine] = QueueCounts{}
	}
	for rows.Next() {
		var name string
		var c QueueCounts
		if err := rows.Scan(&name, &c.Pending, &c.Active, &c.Retry); err != nil {
			return nil, err
		}
		// Never turn an arbitrary stored value into a new metric label.
		if _, known := counts[name]; known {
			counts[name] = c
		}
	}
	return counts, rows.Err()
}
