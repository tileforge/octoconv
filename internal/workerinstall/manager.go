// Package workerinstall connects the Standalone API to one owner-started
// installer. Only the host process can use Docker. No jobs survive disconnects.
package workerinstall

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"regexp"
	"slices"
	"sync"
	"time"

	"github.com/google/uuid"
)

const socket = "/tmp/octoconv-installer.sock"

type Package struct {
	Profile string `json:"profile"`
	Target  string `json:"target"`
	Current string `json:"current"`
	Action  string `json:"action"`
	Roles   int    `json:"roles"`
}
type Operation struct {
	ClientID uuid.UUID `json:"-"`
	UserID   uuid.UUID `json:"-"`
	ID       string    `json:"id"`
	Profile  string    `json:"profile"`
	Action   string    `json:"action"`
	Target   string    `json:"target"`
	Phase    string    `json:"phase"`
}
type Snapshot struct {
	Online    bool       `json:"online"`
	Revision  string     `json:"revision"`
	Packages  []Package  `json:"packages"`
	Operation *Operation `json:"operation,omitempty"`
}
type update struct {
	Heartbeat bool      `json:"heartbeat"`
	Packages  []Package `json:"packages"`
	ID        string    `json:"id"`
	Phase     string    `json:"phase"`
}

var (
	ErrOffline     = errors.New("worker installer offline")
	ErrStale       = errors.New("worker catalog changed or busy")
	namePattern    = regexp.MustCompile(`^[a-z][a-z0-9-]{0,40}$`)
	versionPattern = regexp.MustCompile(`^git-[0-9a-f]{12}$`)
)

type Manager struct {
	observe func(Operation)
	mu      sync.Mutex
	peer    net.Conn
	state   Snapshot
	busy    bool
}

func (m *Manager) Snapshot() Snapshot {
	m.mu.Lock()
	defer m.mu.Unlock()
	// Catalogs and operation objects are replaced, never mutated in place.
	return m.state
}

func (m *Manager) Start(profile, action, revision string, client, user uuid.UUID) (Operation, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.state.Online {
		return Operation{}, ErrOffline
	}
	if m.busy || revision != m.state.Revision || (action != "install" && action != "update") {
		return Operation{}, ErrStale
	}
	for _, p := range m.state.Packages {
		if profile != p.Profile || action != p.Action {
			continue
		}
		op := Operation{ClientID: client, UserID: user, ID: uuid.NewString(), Profile: p.Profile, Action: p.Action, Target: p.Target, Phase: "queued"}
		if err := m.peer.SetWriteDeadline(time.Now().Add(2 * time.Second)); err != nil {
			return Operation{}, ErrOffline
		}
		if err := json.NewEncoder(m.peer).Encode(op); err != nil {
			_ = m.peer.Close()
			return Operation{}, ErrOffline
		}
		m.busy = true
		m.state.Revision = uuid.NewString()
		m.state.Operation = &op
		if m.observe != nil {
			m.observe(op)
		}
		return op, nil
	}
	return Operation{}, ErrStale
}

func validCatalog(items []Package) bool {
	if len(items) == 0 || len(items) > 64 {
		return false
	}
	seen := map[string]bool{}
	for _, p := range items {
		if !namePattern.MatchString(p.Profile) || seen[p.Profile] || !versionPattern.MatchString(p.Target) ||
			p.Roles < 1 || p.Roles > 8 || !slices.Contains([]string{"install", "update", "current", "blocked"}, p.Action) ||
			(p.Current != "" && p.Current != "unknown" && !versionPattern.MatchString(p.Current)) {
			return false
		}
		seen[p.Profile] = true
	}
	return true
}

func (m *Manager) receive(u update) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if u.Packages != nil {
		if !validCatalog(u.Packages) {
			return false
		}
		if !m.state.Online || !slices.Equal(m.state.Packages, u.Packages) {
			m.state.Revision = uuid.NewString()
		}
		m.state.Online = true
		m.state.Packages = u.Packages
	}
	if u.Phase == "" {
		return u.Packages != nil || u.Heartbeat
	}
	if !m.busy || m.state.Operation.ID != u.ID {
		return false
	}
	op := *m.state.Operation
	switch u.Phase {
	case "building", "preparing", "draining", "starting", "checking", "restoring":
	case "done", "busy", "changed", "failed", "restored", "recovery":
		if u.Packages == nil {
			return false
		}
		m.busy = false
		m.state.Revision = uuid.NewString()

	default:
		return false
	}
	op.Phase = u.Phase
	if !m.busy && m.observe != nil {
		m.observe(op)
	}
	m.state.Operation = &op
	return true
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
		if m.busy {
			op := *m.state.Operation
			op.Phase = "interrupted"
			if m.observe != nil {
				m.observe(op)
			}
			m.state.Operation = &op
		}
		m.peer = nil
		m.busy = false
		m.state.Online = false
		m.state.Packages = nil
		m.state.Revision = ""
	}()
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	scanner := bufio.NewScanner(conn)
	for {
		// Heartbeats continue while Docker builds images.
		if conn.SetReadDeadline(time.Now().Add(60*time.Second)) != nil || !scanner.Scan() {
			return
		}
		var u update
		if json.Unmarshal(scanner.Bytes(), &u) != nil || !m.receive(u) {
			return
		}
	}
}

// Listen runs only inside the Standalone Core container. This socket is
// private to its user and is never mounted into a worker or the UI.
func Listen(ctx context.Context, observe func(Operation)) (*Manager, error) {
	if info, err := os.Lstat(socket); err == nil && info.Mode()&os.ModeSocket != 0 {
		if err = os.Remove(socket); err != nil {
			return nil, err
		}
	}
	l, err := net.Listen("unix", socket)
	if err != nil {
		return nil, err
	}
	if err = os.Chmod(socket, 0600); err != nil {
		l.Close()
		return nil, err
	}
	m := &Manager{observe: observe}
	context.AfterFunc(ctx, func() { _ = l.Close() })
	go func() {
		for {
			conn, err := l.Accept()
			if err != nil {
				return
			}
			go m.serve(ctx, conn)
		}
	}()
	return m, nil
}

// Bridge is used by docker compose exec -T. Either EOF ends the CLI process.
func Bridge(ctx context.Context) error { return BridgeTo(ctx, socket) }

// BridgeTo connects a fixed host command to its private in-container socket.
func BridgeTo(ctx context.Context, endpoint string) error {
	conn, err := net.DialTimeout("unix", endpoint, 3*time.Second)
	if err != nil {
		return err
	}
	defer conn.Close()
	done := make(chan error, 2)
	go func() { _, e := io.Copy(conn, os.Stdin); done <- e }()
	go func() { _, e := io.Copy(os.Stdout, conn); done <- e }()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case err := <-done:
		return err
	}
}
