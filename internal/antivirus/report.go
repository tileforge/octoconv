package antivirus

import (
	"io"
	"time"

	"github.com/google/uuid"
)

const MaxBytes int64 = 100 << 20

const (
	Clean      = "no_detection"
	Detected   = "detected"
	Incomplete = "incomplete"
	Error      = "error"
	MaxAge     = 72 * time.Hour
)

type Report struct {
	ID              uuid.UUID  `json:"id"`
	Verdict         string     `json:"verdict"`
	Reason          string     `json:"reason,omitempty"`
	Signature       string     `json:"signature,omitempty"`
	Engine          string     `json:"engine"`
	EngineVersion   string     `json:"engine_version,omitempty"`
	DatabaseVersion int        `json:"database_version,omitempty"`
	Updated         *time.Time `json:"database_updated_at,omitempty"`
	Checked         time.Time  `json:"checked_at"`
	Duration        int64      `json:"duration_ms"`
	Cached          bool       `json:"cached"`
}

type Input struct {
	Client uuid.UUID
	Policy string
	File   io.ReaderAt
	Size   int64
}
