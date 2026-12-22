package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/tileforge/octoconv/internal/audit"
	"github.com/tileforge/octoconv/internal/db"
	"github.com/tileforge/octoconv/internal/workerproto"
)

const workerUsage = `Usage: octoconv worker COMMAND

On the Core host (ROLE is the exact service name or worker UUID)
  list [--json]           List workers and open sessions
  status ROLE [--json]    Show the worker and individual sessions
  disable ROLE            Pause new work until enabled
  enable ROLE             Resume a paused role
  drain ROLE              Drain currently open sessions
  revoke ROLE --confirm   Permanently revoke all replicas

On the issuer or a remote host
  token create --type ROLE [--ttl 10m]
  join --core URL --token-file PATH --ca-fingerprint SHA256 [--out DIR]
  renew [--identity DIR] [--watch]`

type adminCommand struct {
	action, target string
	json           bool
}

func parseAdmin(args []string) (adminCommand, error) {
	if len(args) == 0 {
		return adminCommand{}, errors.New(workerUsage)
	}
	c := adminCommand{action: args[0]}
	rest := args[1:]
	switch c.action {
	case "list", "status":
		if len(rest) > 0 && rest[len(rest)-1] == "--json" {
			c.json = true
			rest = rest[:len(rest)-1]
		}
		if c.action == "list" && len(rest) == 0 {
			return c, nil
		}
		if c.action == "list" {
			return adminCommand{}, errors.New(workerUsage)
		}
	case "disable", "enable", "drain":
	case "revoke":
		if len(rest) != 2 || rest[1] != "--confirm" {
			return adminCommand{}, errors.New("permanent revocation affects every replica. Use worker revoke ROLE --confirm")
		}
		rest = rest[:1]
	default:
		return adminCommand{}, errors.New(workerUsage)
	}
	if len(rest) != 1 || rest[0] == "" || strings.HasPrefix(rest[0], "-") {
		return adminCommand{}, errors.New(workerUsage)
	}
	c.target = rest[0]
	return c, nil
}

// docker compose exec does not inherit the API launcher's process environment.
// Read the same mounted password here without putting it on the command line.
func operatorPool(ctx context.Context) (*pgxpool.Pool, error) {
	if os.Getenv("DATABASE_URL") != "" {
		return db.Connect(ctx)
	}
	raw, err := os.ReadFile("/run/db/password")
	if err != nil || len(raw) == 0 {
		return nil, errors.New("run worker administration in the Standalone core container or set DATABASE_URL")
	}
	cfg, err := pgxpool.ParseConfig("postgres://octo@postgres:5432/octo_db")
	if err != nil {
		return nil, err
	}
	cfg.ConnConfig.Password = strings.TrimRight(string(raw), "\r\n")
	cfg.MaxConns = 1
	return pgxpool.NewWithConfig(ctx, cfg)
}

func workerAdmin(ctx context.Context, args []string, out io.Writer) error {
	cmd, err := parseAdmin(args)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	pool, err := operatorPool(ctx)
	if err != nil {
		return err
	}
	defer pool.Close()
	return cmd.run(audit.CLI(ctx), workerproto.NewRepo(pool), "/identity", out)
}

// Only installed roles can be addressed by name. An operator can also
// administer an external catalog by UUID without local identity files.
func adminTarget(root, target string) (uuid.UUID, error) {
	if id, err := uuid.Parse(target); err == nil && id != uuid.Nil && id.String() == target {
		return id, nil
	}
	for _, w := range catalog {
		if target == w.role {
			id, _, err := approvedFiles(root, w)
			if err != nil {
				return uuid.Nil, fmt.Errorf("resolve %s (use the UUID for an external catalog): %w", target, err)
			}
			return id, nil
		}
	}
	return uuid.Nil, errors.New("expected an exact role name or worker UUID from worker list")
}

func (c adminCommand) run(ctx context.Context, repo *workerproto.Repo, root string, out io.Writer) error {
	var id uuid.UUID
	if c.action != "list" {
		var err error
		id, err = adminTarget(root, c.target)
		if err != nil {
			return err
		}
	}
	switch c.action {
	case "disable", "enable":
		if err := repo.SetWorkerPaused(ctx, id, c.action == "disable"); err != nil {
			return err
		}
		state := "enabled"
		if c.action == "disable" {
			state = "disabled"
		}
		_, err := fmt.Fprintf(out, "%s %s\n", id, state)
		return err
	case "drain":
		view, err := repo.DrainWorker(ctx, id)
		if err != nil {
			return err
		}
		draining := 0
		for _, session := range view.Sessions {
			if session.State == "draining" {
				draining++
			}
		}
		_, err = fmt.Fprintf(out, "%s draining %d session(s)\n", id, draining)
		return err
	case "revoke":
		if err := repo.RevokeWorker(ctx, id); err != nil {
			return err
		}
		_, err := fmt.Fprintf(out, "%s revoked\n", id)
		return err
	}
	views, err := repo.ListWorkers(ctx)
	if err != nil {
		return err
	}
	roles := make(map[string]string)
	for _, w := range catalog {
		uid, _, err := approvedFiles(root, w)
		if err == nil {
			roles[uid.String()] = w.role
		}
	}
	reports := make([]workerReport, 0, len(views))
	for _, v := range views {
		if id != uuid.Nil && v.WorkerID != id.String() {
			continue
		}
		report := workerReport{WorkerView: v, Role: roles[v.WorkerID], DispatchState: v.Dispatch}
		for _, s := range v.Sessions {
			if s.State == "ready" {
				report.Ready++
			}
			report.Active += s.ActiveAttempts
		}
		reports = append(reports, report)
	}
	if c.action == "status" && len(reports) == 0 {
		return workerproto.ErrWorkerNotFound
	}
	sort.SliceStable(reports, func(i, j int) bool { return reports[i].Role < reports[j].Role })
	if c.json {
		if c.action == "status" {
			return json.NewEncoder(out).Encode(reports[0])
		}
		return json.NewEncoder(out).Encode(reports)
	}
	return printWorkers(out, reports, c.action == "status")
}

type workerReport struct {
	workerproto.WorkerView
	Role          string `json:"role"`
	DispatchState string `json:"dispatch"`
	Ready         int    `json:"ready_sessions"`
	Active        int    `json:"active_attempts"`
}

func printWorkers(out io.Writer, reports []workerReport, detail bool) error {
	w := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
	fmt.Fprintln(w, "ROLE\tDISPATCH\tREADY/OPEN\tACTIVE\tWORKER ID")
	for _, r := range reports {
		role := r.Role
		if role == "" {
			role = "-"
		}
		fmt.Fprintf(w, "%s\t%s\t%d/%d\t%d\t%s\n", role, r.DispatchState, r.Ready, len(r.Sessions), r.Active, r.WorkerID)
		if !detail {
			continue
		}
		if r.CapabilityID != nil && r.CapabilityVersion != nil {
			fmt.Fprintf(w, "\nCapability %s v%d\n", *r.CapabilityID, *r.CapabilityVersion)
		}
		if len(r.Sessions) == 0 {
			fmt.Fprintln(w, "No open sessions")
			continue
		}
		fmt.Fprintln(w, "\nSESSION ID\tSTATE\tACTIVE\tLAST HEARTBEAT (UTC)")
		for _, s := range r.Sessions {
			beat := "-"
			if s.LastHeartbeatAt != nil {
				beat = s.LastHeartbeatAt.UTC().Format(time.RFC3339)
			}
			fmt.Fprintf(w, "%s\t%s\t%d\t%s\n", s.SessionID, s.State, s.ActiveAttempts, beat)
		}
	}
	return w.Flush()
}
