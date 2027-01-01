// Package search talks to the optional private library index.
package search

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"errors"
	"io"
	"net/http"
	"time"

	"github.com/google/uuid"
)

const maxBody = 256 << 10

var (
	errUnavailable = errors.New("library search unavailable")
	ErrStale       = errors.New("expired search lease")
)

type Client struct {
	url, token string
	http       *http.Client
}

func newClient(url, token string, transport *http.Transport) *Client {
	return &Client{url: url, token: token, http: &http.Client{
		Timeout:       5 * time.Second,
		Transport:     transport,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

// Keep service responses and transport errors (which can include URLs)
// out of API errors and logs. Empty responses must be exactly 204.
func (c *Client) post(ctx context.Context, owner uuid.UUID, action string, body, dst any) error {
	data, err := json.Marshal(body)
	if err != nil || owner == uuid.Nil || len(data) > maxBody {
		return errUnavailable
	}
	url := c.url + "/v1/clients/" + owner.String() + "/" + action
	r, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(data))
	if err != nil {
		return errUnavailable
	}
	r.Header.Set("Authorization", "Bearer "+c.token)
	r.Header.Set("Content-Type", "application/json")
	resp, err := c.http.Do(r)
	if err != nil {
		return errUnavailable
	}
	defer resp.Body.Close()
	if action == "complete" && resp.StatusCode == 409 {
		return ErrStale
	}
	if dst == nil && resp.StatusCode == http.StatusNoContent {
		return nil
	}
	if dst == nil || resp.StatusCode != http.StatusOK || resp.ContentLength > maxBody {
		return errUnavailable
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxBody+1))
	if err != nil || len(raw) > maxBody || json.Unmarshal(raw, dst, json.RejectUnknownMembers(true)) != nil {
		return errUnavailable
	}
	return nil
}
