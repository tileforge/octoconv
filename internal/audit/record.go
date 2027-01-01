// Package audit records committed administrative changes without recording
// request bodies, authentication material or file details.
package audit

import (
	"context"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

type actorKey struct{}
type actor struct {
	source string
	id     *uuid.UUID
	name   string
}

// Operator is called only after the server authorizes the authenticated client.
func Operator(ctx context.Context, id uuid.UUID, name string) context.Context {
	return context.WithValue(ctx, actorKey{}, actor{"api", &id, name})
}

// CLI identifies an administrative command. Shell usernames are not verified.
func CLI(ctx context.Context) context.Context {
	return context.WithValue(ctx, actorKey{}, actor{source: "cli"})
}

type Change struct {
	Field  string  `json:"field"`
	Before *string `json:"before"`
	After  *string `json:"after"`
}

// Details is a closed list. Keep options, credentials, hashes, workflow
// documents, client-supplied descriptions and input paths out of this type.
type Details struct {
	InvitationID      string     `json:"invitation_id,omitempty"`
	TTLSeconds        int        `json:"ttl_seconds,omitempty"`
	CertificateSerial string     `json:"certificate_serial,omitempty"`
	Slot              string     `json:"slot,omitempty"`
	KeyID             *uuid.UUID `json:"key_id,omitempty"`
	Engine            string     `json:"engine,omitempty"`
	Changes           []Change   `json:"changes,omitempty"`
	Version           int        `json:"version,omitempty"`
	Sessions          int64      `json:"sessions,omitempty"`
	Clients           int        `json:"clients,omitempty"`
	Steps             int        `json:"steps,omitempty"`
}

type Event struct {
	Action   string
	TargetID *uuid.UUID
	Name     string
	Details  Details
}

// Record runs on the mutation's own transaction. An insert failure must
// abort that transaction. Non-administrative callers do not set an actor.
func Record(ctx context.Context, tx pgx.Tx, event Event) error {
	who, ok := ctx.Value(actorKey{}).(actor)
	if !ok {
		return nil
	}
	table := "operator_events"
	switch event.Action {
	case "notifications.rules", "notifications.claimed", "notifications.released":
		table = "notification_events"
	}
	_, err := tx.Exec(ctx, `INSERT INTO `+table+`
   (source,actor_id,actor_name,action,target_id,target_name,details)
   VALUES($1,$2,$3,$4,$5,COALESCE(
      CASE split_part($4::text,'.',1)
        WHEN 'client' THEN (SELECT name FROM clients WHERE id=$5)
        WHEN 'limits' THEN (SELECT name FROM clients WHERE id=$5)
        WHEN 'key' THEN (SELECT name FROM clients WHERE id=$5)
        WHEN 'worker' THEN (SELECT id FROM worker_capabilities WHERE worker_id=$5)
      END,$6),$7)`, who.source, who.id, who.name, event.Action, event.TargetID, event.Name, event.Details)
	if err != nil {
		return fmt.Errorf("record operator change: %w", err)
	}
	return nil
}
