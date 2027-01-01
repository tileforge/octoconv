// Package backups connects the local administrator API to the owner-run
// Standalone backup process. Only the host handles paths, Docker and keys.
package backups

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"regexp"
	"slices"
	"sync"
	"time"

	"github.com/google/uuid"
)

const Socket = "/tmp/octoconv-backups.sock"

type Policy struct {
	Daily  bool   `json:"daily"`
	At     string `json:"at"`
	Keep   int    `json:"keep"`
	MaxAge int    `json:"max_age_hours"`
}

type Archive struct {
	Name    string `json:"name"`
	Created int64  `json:"created"`
	Bytes   int64  `json:"bytes"`
	Managed bool   `json:"managed"`
	Check   string `json:"check"`
}
type Operation struct {
	ID        string `json:"id"`
	Action    string `json:"action"`
	Phase     string `json:"phase"`
	Archive   string `json:"archive"`
	At        int64  `json:"at"`
	Scheduled bool   `json:"scheduled"`
}
type Snapshot struct {
	Online    bool       `json:"online"`
	Revision  string     `json:"revision"`
	Next      int64      `json:"next"`
	Policy    Policy     `json:"policy"`
	CanVerify bool       `json:"can_verify"`
	Items     []Archive  `json:"items"`
	Count     int        `json:"count"`
	Latest    int64      `json:"latest"`
	Failed    bool       `json:"failed"`
	Operation *Operation `json:"operation,omitempty"`
}
type Command struct {
	ID       string  `json:"id"`
	Revision string  `json:"revision"`
	Action   string  `json:"action"`
	Archive  string  `json:"archive"`
	Policy   *Policy `json:"policy,omitempty"`
}

var (
	ErrOffline  = errors.New("backup manager is offline")
	ErrBusy     = errors.New("backup state changed or busy")
	ErrInvalid  = errors.New("invalid backup command")
	clock       = regexp.MustCompile(`^([01][0-9]|2[0-3]):[0-5][0-9]$`)
	archiveName = regexp.MustCompile(`^octoconv-[a-z0-9][a-z0-9_-]*-[0-9]{8}T[0-9]{6}Z-[0-9a-f]{8}\.tar\.gz\.age$`)
)

func (p Policy) Valid() bool {
	return clock.MatchString(p.At) && (p.Keep == 0 || p.Keep >= 2 && p.Keep <= 365) && p.MaxAge >= 0 && p.MaxAge <= 8760
}
func (s Snapshot) valid() bool {
	if uuid.Validate(s.Revision) != nil || !s.Policy.Valid() || s.Count < len(s.Items) || s.Items == nil || len(s.Items) > 100 || s.Latest < 0 || s.Next < 0 {
		return false
	}
	for _, a := range s.Items {
		if len(a.Name) > 255 || !archiveName.MatchString(a.Name) || a.Bytes < 0 || a.Created <= 0 ||
			!slices.Contains([]string{"unknown", "saved", "unchanged", "verified", "failed"}, a.Check) {
			return false
		}
	}
	if op := s.Operation; op != nil {
		if uuid.Validate(op.ID) != nil || !slices.Contains([]string{"create", "verify", "settings"}, op.Action) ||
			!slices.Contains([]string{"running", "done", "failed", "interrupted"}, op.Phase) ||
			(op.Archive != "" && !archiveName.MatchString(op.Archive)) {
			return false
		}
	}
	return true
}

type Manager struct {
	mu    sync.Mutex
	peer  net.Conn
	state Snapshot
}

func (m *Manager) Snapshot() Snapshot {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.state
}

func (m *Manager) Start(c Command) (Operation, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	s := m.state
	if !s.Online || m.peer == nil {
		return Operation{}, ErrOffline
	}
	if s.Revision != c.Revision || s.Operation != nil && slices.Contains([]string{"running", "queued"}, s.Operation.Phase) {
		return Operation{}, ErrBusy
	}
	switch c.Action {
	case "settings":
		if c.Policy == nil || !c.Policy.Valid() || c.Archive != "" {
			return Operation{}, ErrInvalid
		}
	case "verify":
		if c.Policy != nil || !slices.ContainsFunc(s.Items, func(a Archive) bool {
			return a.Name == c.Archive && (a.Managed || s.CanVerify)
		}) {
			return Operation{}, ErrInvalid
		}
	case "create":
		if c.Archive != "" || c.Policy != nil {
			return Operation{}, ErrInvalid
		}
	default:
		return Operation{}, ErrInvalid
	}
	c.ID = uuid.NewString()
	if m.peer.SetWriteDeadline(time.Now().Add(2*time.Second)) != nil {
		return Operation{}, ErrOffline
	}
	if err := json.NewEncoder(m.peer).Encode(c); err != nil {
		_ = m.peer.Close()
		return Operation{}, ErrOffline
	}
	op := Operation{ID: c.ID, Phase: "queued", Archive: c.Archive, Action: c.Action, At: time.Now().Unix()}
	m.state.Operation = &op
	return op, nil
}

func (m *Manager) serve(ctx context.Context, conn net.Conn) {
	defer conn.Close()
	m.mu.Lock()
	if m.peer != nil {
		m.mu.Unlock()
		return
	}
	m.peer = conn
	m.mu.Unlock()
	defer func() {
		m.mu.Lock()
		defer m.mu.Unlock()
		m.peer = nil
		m.state.Online = false
	}()
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	scan := bufio.NewScanner(conn)
	for {
		if conn.SetReadDeadline(time.Now().Add(30*time.Second)) != nil || !scan.Scan() {
			return
		}
		var next Snapshot
		if json.Unmarshal(scan.Bytes(), &next) != nil || !next.valid() {
			return
		}
		next.Online = true
		m.mu.Lock()
		// An in-flight heartbeat may predate the command just written.
		if !m.state.Online || m.state.Operation == nil || m.state.Operation.Phase != "queued" || next.Revision != m.state.Revision {
			m.state = next
		}
		m.mu.Unlock()
	}
}

func Listen(ctx context.Context) (*Manager, error) {
	if info, err := os.Lstat(Socket); err == nil && info.Mode()&os.ModeSocket != 0 {
		if err = os.Remove(Socket); err != nil {
			return nil, err
		}
	}
	listener, err := net.Listen("unix", Socket)
	if err != nil {
		return nil, err
	}
	if err = os.Chmod(Socket, 0600); err != nil {
		listener.Close()
		return nil, err
	}
	m := &Manager{}
	context.AfterFunc(ctx, func() { _ = listener.Close() })
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go m.serve(ctx, conn)
		}
	}()
	return m, nil
}
