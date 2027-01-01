package search

import (
	"context"

	"github.com/google/uuid"
)

type Query struct {
	Ref
	Mode  string `json:"mode"`
	Limit int    `json:"limit"`
	Files []File `json:"files"`
}

type Match struct {
	Ref
	Match      string   `json:"match"`
	Score      *float64 `json:"score"`
	Scale      *float64 `json:"scale"`
	HolesDelta *int     `json:"holes_delta"`
}

type Results struct {
	Status  string  `json:"status"`
	Indexed *int    `json:"indexed"`
	Matches []Match `json:"matches"`
}

func (c *Client) Query(ctx context.Context, owner uuid.UUID, q Query) (Results, error) {
	var res Results
	if err := c.post(ctx, owner, "query", q, &res); err != nil || !res.valid(q) {
		return Results{}, errUnavailable
	}
	return res, nil
}

func (res Results) valid(q Query) bool {
	if res.Indexed == nil || *res.Indexed < 0 || *res.Indexed > len(q.Files) || res.Matches == nil || len(res.Matches) > q.Limit {
		return false
	}
	switch res.Status {
	case "ready":
		if *res.Indexed == 0 {
			return false
		}
	case "unavailable", "indexing":
		if *res.Indexed == len(q.Files) {
			return false
		}
	default:
		return false
	}
	allowed := make(map[string]Ref, len(q.Files))
	for _, f := range q.Files {
		if f.ID != q.ID {
			allowed[f.ID] = f.Ref
		}
	}
	var prev *Match
	for i := range res.Matches {
		m := &res.Matches[i]
		if v, ok := allowed[m.ID]; !ok || v != m.Ref || m.Score == nil || *m.Score < 0 || *m.Score > 1 {
			return false
		}
		delete(allowed, m.ID)
		switch m.Match {
		case "duplicate":
			if *m.Score != 1 || m.Scale != nil || m.HolesDelta != nil || (prev != nil && prev.Match != "duplicate") {
				return false
			}
		case "similar":
			if q.Mode == "duplicates" || res.Status != "ready" || m.Scale == nil || *m.Scale <= 0 ||
				m.HolesDelta == nil || *m.HolesDelta < -256 || *m.HolesDelta > 256 {
				return false
			}
		default:
			return false
		}
		if prev != nil && prev.Match == m.Match && (*prev.Score < *m.Score || *prev.Score == *m.Score && prev.ID > m.ID) {
			return false
		}
		prev = m
	}
	return q.Mode != "duplicates" || len(res.Matches) == 0 || (res.Status == "ready" && *res.Indexed > len(res.Matches))
}
