// Package enrollment defines the private, local interface between Core
// and Standalone's offline issuer. Neither the relay nor a worker mounts it.
package enrollment

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
)

const (
	Socket   = "/join/renew/admin.sock"
	Path     = "/internal/v1/enrollment"
	MaxReply = 1 << 20
)

var ErrDenied = errors.New("enrollment request denied")

type Invitation struct {
	Core    string    `json:"core"`
	Role    string    `json:"role"`
	ID      uuid.UUID `json:"worker_id"`
	Expires time.Time `json:"expires"`
	CA      []byte    `json:"ca_der"`
	Seed    []byte    `json:"secret"`
}

type Pending struct {
	Reference string    `json:"id"`
	Expires   time.Time `json:"expires"`
}

type Certificate struct {
	Serial    string    `json:"serial"`
	Expires   time.Time `json:"expires"`
	Revoked   bool      `json:"revoked"`
	Connected bool      `json:"connected"`
}

type Inventory struct {
	ID           uuid.UUID     `json:"worker_id"`
	Role         string        `json:"role"`
	Core         string        `json:"core"`
	Fingerprint  string        `json:"ca_fingerprint"`
	Allowed      bool          `json:"can_invite"`
	Pending      []Pending     `json:"invitations"`
	Certificates []Certificate `json:"certificates"`
}

// Request and Reply only travel over the Unix socket. Select one typed
// response for each public operation instead of forwarding the envelope.
type Request struct {
	Action    string
	ID        uuid.UUID
	TTL       int
	Reference string
	Serial    string
}

type Reply struct {
	Inventory *Inventory  `json:",omitempty"`
	Ticket    *Invitation `json:",omitempty"`
	Reference string      `json:",omitempty"`
	Issuer    string      `json:",omitempty"`
}

type Control interface {
	Exchange(context.Context, Request) (Reply, error)
}
