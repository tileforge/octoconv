package search

import (
	"context"
	"encoding/json"

	"github.com/google/uuid"
)

type Ref struct {
	ID      string `json:"id"`
	Version string `json:"version"`
}

type File struct {
	Ref
	Step bool `json:"step"`
}

type Item struct {
	Ref
	Lease    uuid.UUID  `json:"lease"`
	NeedHash bool       `json:"need_hash"`
	NeedCAD  bool       `json:"need_cad"`
	JobID    *uuid.UUID `json:"job_id"`
}

type Completion struct {
	Ref
	Lease        uuid.UUID       `json:"lease"`
	SHA256       string          `json:"sha256,omitempty"`
	JobID        *uuid.UUID      `json:"job_id,omitempty"`
	Fingerprint  json.RawMessage `json:"fingerprint,omitempty"`
	RetrySeconds int             `json:"retry_seconds"`
}

// Claim reconciles the entire owner's catalog, including a last-file delete.
func (c *Client) Claim(ctx context.Context, owner uuid.UUID, files []File, cad bool) (*Item, error) {
	var reply struct {
		Item *Item `json:"item"`
	}
	if files == nil || len(files) > 1000 {
		return nil, errUnavailable
	}
	err := c.post(ctx, owner, "claim", map[string]any{"files": files, "cad": cad}, &reply)
	item := reply.Item
	if err != nil || item == nil {
		return nil, err
	}
	for _, file := range files {
		if file.Ref == item.Ref && item.Lease != uuid.Nil && (item.NeedHash || item.NeedCAD) &&
			(!item.NeedCAD || (cad && file.Step)) &&
			(item.JobID == nil || (*item.JobID != uuid.Nil && item.NeedCAD)) {
			return item, nil
		}
	}
	return nil, errUnavailable
}

func (c *Client) Complete(ctx context.Context, owner uuid.UUID, result Completion) error {
	return c.post(ctx, owner, "complete", result, nil)
}

func (c *Client) Forget(ctx context.Context, owner uuid.UUID, file Ref) error {
	return c.post(ctx, owner, "forget", file, nil)
}

func (c *Client) Reset(ctx context.Context, owner uuid.UUID) error {
	return c.post(ctx, owner, "reset", struct{}{}, nil)
}
