package enrollment

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"time"
)

type socket struct{ transport http.Transport }

func NewControl() Control {
	return &socket{transport: http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", Socket)
		},
		IdleConnTimeout: 15 * time.Second, MaxConnsPerHost: 8,
	}}
}

func (s *socket) Exchange(ctx context.Context, request Request) (Reply, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	raw, err := json.Marshal(request)
	if err != nil {
		return Reply{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://issuer"+Path, bytes.NewReader(raw))
	if err != nil {
		return Reply{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	// RoundTrip does not follow redirects or use the system HTTP proxy.
	response, err := s.transport.RoundTrip(req)
	if err != nil {
		return Reply{}, err
	}
	defer response.Body.Close()
	if response.StatusCode == http.StatusForbidden {
		return Reply{}, ErrDenied
	}
	if response.StatusCode != http.StatusOK {
		return Reply{}, errors.New("issuer unavailable")
	}
	data, err := io.ReadAll(io.LimitReader(response.Body, MaxReply+1))
	var result Reply
	if err != nil || len(data) > MaxReply || json.Unmarshal(data, &result) != nil {
		return Reply{}, errors.New("invalid issuer response")
	}
	return result, nil
}
