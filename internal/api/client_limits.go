package api

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"math"
	"strconv"

	"github.com/tileforge/octoconv/internal/clients"
	"github.com/tileforge/octoconv/internal/convert"
)

// Decimal strings preserve every int64 value across a browser round trip.
type engineLimit struct {
	Engine     string  `json:"engine"`
	Concurrent *int    `json:"max_concurrent"`
	DailyJobs  *string `json:"max_daily_jobs"`
	DailyBytes *string `json:"max_daily_bytes"`
}

func (l *engineLimit) UnmarshalJSON(data []byte) error {
	if !decodeClientFields(json.NewDecoder(bytes.NewReader(data)), map[string]any{
		"engine": &l.Engine, "max_concurrent": &l.Concurrent, "max_daily_jobs": &l.DailyJobs, "max_daily_bytes": &l.DailyBytes,
	}) {
		return errors.New("invalid engine limits")
	}
	return nil
}

func decimalCap(v *int64) *string {
	if v == nil {
		return nil
	}
	s := strconv.FormatInt(*v, 10)
	return &s
}

func parseCap(s *string) (*int64, bool) {
	if s == nil {
		return nil, true
	}
	v, err := strconv.ParseInt(*s, 10, 64)
	if err != nil || v < 0 || strconv.FormatInt(v, 10) != *s {
		return nil, false
	}
	return &v, true
}

type limitUpdate struct {
	Mode     string        `json:"enforcement_mode"`
	Revision string        `json:"revision"`
	Limits   []engineLimit `json:"limits"`
}

func (u limitUpdate) settings() (clients.QuotaSettings, bool) {
	var cfg clients.QuotaSettings
	if _, err := hex.DecodeString(u.Revision); err != nil {
		return cfg, false
	}
	if (u.Mode != "observe" && u.Mode != "enforce") || len(u.Revision) != 64 || len(u.Limits) != len(convert.AllEngines()) {
		return cfg, false
	}
	cfg.Mode, cfg.Revision = u.Mode, u.Revision
	seen := map[string]bool{}
	for _, row := range u.Limits {
		jobs, okJobs := parseCap(row.DailyJobs)
		size, okSize := parseCap(row.DailyBytes)
		if !convert.IsKnownEngine(row.Engine) || seen[row.Engine] || !okJobs || !okSize ||
			(row.Concurrent != nil && (*row.Concurrent < 0 || *row.Concurrent > math.MaxInt32)) {
			return cfg, false
		}
		seen[row.Engine] = true
		cfg.Limits = append(cfg.Limits, clients.Limit{Engine: row.Engine, MaxConcurrent: row.Concurrent, MaxDailyJobs: jobs, MaxDailyBytes: size})
	}
	return cfg, true
}
