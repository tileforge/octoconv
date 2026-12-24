package notifications

import (
	"context"
	"crypto/sha256"
	"errors"
	"io"
	"log"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/tileforge/octoconv/internal/webhook"
)

// Incident delivery is configured by the host. Never take a URL, key or
// payload fields from a job callback, an API client, or a worker message.
type Webhook struct {
	url         string
	destination [32]byte
	secret      []byte
	sender      Sender
}

type Sender interface {
	Deliver(context.Context, string, []byte, int64, string) (int, error)
}

// NewWebhook returns nil for an unconfigured host. Parse failures must not
// reveal a receiver URL, a local key path or the signing key in startup logs.
func NewWebhook(getenv func(string) string, sender Sender) (*Webhook, error) {
	raw := strings.TrimSpace(getenv("NOTIFICATION_WEBHOOK_URL"))
	key := getenv("NOTIFICATION_WEBHOOK_SECRET")
	path := getenv("NOTIFICATION_WEBHOOK_SECRET_FILE")
	if raw == "" && key == "" && path == "" {
		return nil, nil
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || strings.Contains(raw, "#") {
		return nil, errors.New("NOTIFICATION_WEBHOOK_URL must be an absolute HTTPS URL without credentials, query or fragment")
	}
	if port := u.Port(); port != "" {
		n, err := strconv.ParseUint(port, 10, 16)
		if err != nil || n == 0 {
			return nil, errors.New("invalid NOTIFICATION_WEBHOOK_URL port")
		}
	}
	if (path == "") == (key == "") {
		return nil, errors.New("set exactly one of NOTIFICATION_WEBHOOK_SECRET and NOTIFICATION_WEBHOOK_SECRET_FILE")
	}
	if path != "" {
		info, err := os.Stat(path)
		if err != nil || !info.Mode().IsRegular() {
			return nil, errors.New("NOTIFICATION_WEBHOOK_SECRET_FILE must be a regular file")
		}
		f, err := os.Open(path)
		if err != nil {
			return nil, errors.New("cannot open NOTIFICATION_WEBHOOK_SECRET_FILE")
		}
		defer f.Close()
		// Permit a trailing CRLF and read one extra byte to reject oversized keys.
		data, err := io.ReadAll(io.LimitReader(f, 4096+3))
		if err != nil {
			return nil, errors.New("cannot read NOTIFICATION_WEBHOOK_SECRET_FILE")
		}
		key = strings.TrimSuffix(strings.TrimSuffix(string(data), "\n"), "\r")
	}
	if len(key) < 32 || len(key) > 4096 || strings.TrimSpace(key) != key || strings.ContainsAny(key, "\r\n") {
		return nil, errors.New("notification webhook requires a single-line signing secret of 32 to 4096 bytes without surrounding whitespace")
	}
	if sender == nil {
		return nil, errors.New("missing notification webhook sender")
	}
	return &Webhook{url: raw, destination: sha256.Sum256([]byte(raw)), secret: []byte(key), sender: sender}, nil
}

// SetWebhook must be called before the scanner and dispatcher start.
func (s *Store) SetWebhook(h *Webhook) { s.hook = h }

// The singleton rule lock serializes the only writer of incident versions.
// Snapshot only the newly published versions. Pending signals, later changes
// to samples, reads and assignments cannot create deliveries.
func (h *Webhook) enqueue(ctx context.Context, tx pgx.Tx, after int64) error {
	_, err := tx.Exec(ctx, `INSERT INTO notification_outbox(version,incident_id,destination,body)
 SELECT version,id,$1,convert_to(jsonb_build_object(
    'event', CASE WHEN closed_at IS NULL THEN 'incident.opened' ELSE 'incident.closed' END,
    'incident_id', id, 'version', version::text, 'occurred_at', coalesce(closed_at,opened_at),
    'kind', kind, 'source', source, 'threshold', threshold,
    'engine', CASE WHEN kind='storage' THEN ''
                   WHEN capability='octoconv.convert.imagepdf' THEN 'imagepdf'
                   WHEN engine='' THEN 'custom' ELSE engine END,
    'reason',reason)::text,'UTF8')
 FROM notification_incidents WHERE version>$2`, h.destination[:], after)
	return err
}

// Claim one attempt without holding a connection during HTTP. An expired
// claim can be retried after a crash. The attempt number fences late ACKs.
// An opening must finish its retries before its close can be claimed.
const claimWebhook = `WITH due AS (
 SELECT q.version FROM notification_outbox q
 WHERE q.destination=$1 AND q.due_at<=now() AND q.expires_at>now() AND q.attempts<5
 AND NOT EXISTS (
   SELECT 1 FROM notification_outbox earlier
   WHERE earlier.incident_id=q.incident_id AND earlier.destination=q.destination
     AND earlier.version<q.version AND earlier.expires_at>now()
     AND (earlier.attempts<5 OR earlier.due_at>now()))
 ORDER BY q.due_at,q.version LIMIT 1 FOR UPDATE OF q SKIP LOCKED
)
UPDATE notification_outbox target SET attempts=target.attempts+1,due_at=now()+interval '30 seconds'
FROM due WHERE target.version=due.version
RETURNING target.version,target.attempts,target.body`

// DeliverNext returns false when no event is ready. Failed HTTP requests
// are rescheduled here. Never log or propagate transport errors containing
// endpoint URLs or response content.
func (s *Store) DeliverNext(parent context.Context) (bool, error) {
	h := s.hook
	if h == nil {
		return false, nil
	}
	var version int64
	var attempt int
	var body []byte
	claim, cancel := context.WithTimeout(parent, 3*time.Second)
	err := s.pool.QueryRow(claim, claimWebhook, h.destination[:]).Scan(&version, &attempt, &body)
	cancel()
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}

	stamp := time.Now().Unix()
	send, cancel := context.WithTimeout(parent, 10*time.Second)
	status, sendErr := h.sender.Deliver(send, h.url, body, stamp, webhook.SignPayload(h.secret, stamp, body))
	cancel()
	if parent.Err() != nil {
		return false, parent.Err()
	}
	ack, cancel := context.WithTimeout(parent, 3*time.Second)
	defer cancel()
	if sendErr != nil || status < 200 || status >= 300 {
		if attempt < 5 {
			delay := [...]int{15, 60, 300, 900}[attempt-1]
			_, err = s.pool.Exec(ack, `UPDATE notification_outbox SET due_at=now()+make_interval(secs=>$3)
     WHERE version=$1 AND attempts=$2`, version, attempt, delay)
			return true, err
		}
		log.Printf("incident webhook exhausted attempts version=%d status=%d", version, status)
	}
	_, err = s.pool.Exec(ack, `DELETE FROM notification_outbox WHERE version=$1 AND attempts=$2`, version, attempt)
	return true, err
}

// RunWebhooks uses a dedicated loop, independent of the notification scan,
// the conversion queue and the Sentry transport.
func (s *Store) RunWebhooks(ctx context.Context) {
	if s.hook == nil {
		return
	}
	timer := time.NewTimer(0)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
			sent, err := s.DeliverNext(ctx)
			if err != nil && ctx.Err() == nil {
				log.Print("incident webhook queue unavailable")
			}
			delay := 2 * time.Second
			if sent && err == nil {
				delay = 100 * time.Millisecond
			}
			timer.Reset(delay)
		}
	}
}
