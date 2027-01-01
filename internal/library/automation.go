package library

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
)

const (
	Moved        = "move"
	MaxRules     = 32
	maxQueued    = 64
	historyLimit = 50
	Queued       = "queued"
	Starting     = "starting"
	Submitted    = "submitted"
	Rejected     = "rejected"
	Skipped      = "skipped"
	Unknown      = "unknown"
)

var (
	ErrFolderUsed    = errors.New("folder has automation rules")
	ErrDuplicateRule = errors.New("duplicate automation rule")
	ErrRuleLimit     = errors.New("automation rule limit")
	errIdle          = errors.New("no pending automation")
)

type Rule struct {
	ID        string `json:"id"`
	Version   string `json:"version"`
	Name      string `json:"name"`
	Event     string `json:"event"`
	FolderID  string `json:"folder_id"`
	Source    string `json:"source"`
	Operation string `json:"operation"`
	Target    string `json:"target"`
	Workflow  string `json:"workflow"`
	Enabled   bool   `json:"enabled"`
}

type Run struct {
	ID       string     `json:"id"`
	Rule     Rule       `json:"rule"`
	FileID   string     `json:"file_id"`
	Filename string     `json:"filename"`
	Created  time.Time  `json:"created_at"`
	Started  *time.Time `json:"started_at,omitempty"`
	State    string     `json:"state"`
	Reason   string     `json:"reason,omitempty"`
	JobID    string     `json:"job_id,omitempty"`
}
type Automation struct {
	Rules []Rule `json:"rules"`
	Runs  []Run  `json:"runs"`
}

func (l Library) Automation(ctx context.Context) (Automation, error) {
	if l.ReadOnly {
		return Automation{}, ErrMissing
	}
	c, _, err := l.read(ctx)
	if err != nil {
		return Automation{}, err
	}
	rows := append([]Run{}, c.Runs...)
	slices.Reverse(rows)
	return Automation{Rules: append([]Rule{}, c.Rules...), Runs: rows}, nil
}

func (l Library) SaveRule(ctx context.Context, rule Rule) (Rule, error) {
	if !ValidName(rule.Name) || len(rule.Name) > 160 || len(rule.Source) > 32 || rule.Source == "" || rule.Target == "" ||
		len(rule.Target) > 32 || len(rule.Operation) > 32 || len(rule.Workflow) > 192 ||
		!slices.Contains([]string{Upload, Source, Result, Moved}, rule.Event) ||
		(rule.Event == Moved && rule.FolderID == "") ||
		(rule.Operation == "" && rule.Workflow == "") || (rule.Operation != "" && rule.Workflow != "") {
		return Rule{}, ErrInvalid
	}
	create := rule.ID == ""
	if create && rule.Version != "" {
		return Rule{}, ErrInvalid
	}
	version := rule.Version
	if create {
		rule.ID = uuid.NewString()
	}
	rule.Version = uuid.NewString()
	err := l.change(ctx, func(c *catalog) error {
		if rule.FolderID != "" && c.Entries[rule.FolderID].Kind != Folder {
			return ErrMissing
		}
		index := -1
		for i, old := range c.Rules {
			if old.ID == rule.ID {
				if create || old.Version != version {
					return ErrConflict
				}
				index = i
			} else if strings.EqualFold(rule.Name, old.Name) || (rule.Enabled && old.Enabled &&
				rule.Event == old.Event && rule.Source == old.Source && rule.Operation == old.Operation &&
				rule.Target == old.Target && rule.Workflow == old.Workflow &&
				(rule.FolderID == old.FolderID || rule.FolderID == "" || old.FolderID == "")) {
				return ErrDuplicateRule
			}
		}
		if create {
			if len(c.Rules) >= MaxRules {
				return ErrRuleLimit
			}
			c.Rules = append(c.Rules, rule)
		} else {
			if index < 0 {
				return ErrMissing
			}
			c.Rules[index] = rule
		}
		// Older writers must fail closed instead of dropping the event journal.
		c.Schema = 2
		return nil
	})
	return rule, err
}

func (l Library) DeleteRule(ctx context.Context, id, version string) error {
	return l.change(ctx, func(c *catalog) error {
		for i, rule := range c.Rules {
			if rule.ID != id {
				continue
			}
			if rule.Version != version {
				return ErrConflict
			}
			c.Rules = slices.Delete(c.Rules, i, i+1)
			return nil
		}
		return ErrMissing
	})
}

// emit runs inside the same conditional index write as the new file or move.
// It performs no I/O, so an ETag collision cannot dispatch the same event twice.
func (c *catalog) emit(file Entry, event string) bool {
	if len(c.Rules) == 0 {
		return false
	}
	matched := false
	count := 0
	for _, r := range c.Runs {
		if r.State == Queued || r.State == Starting {
			count++
		}
	}
	for _, rule := range c.Rules {
		if !rule.Enabled || rule.Event != event || rule.Source != file.Format ||
			(rule.FolderID != "" && rule.FolderID != file.FolderID) {
			continue
		}
		matched = true
		run := Run{ID: uuid.NewString(), Rule: rule, FileID: file.ID, Filename: file.Name, Created: time.Now().UTC(), State: Queued}
		if count >= maxQueued {
			run.State, run.Reason = Rejected, "queue_full"
		} else {
			count++
		}
		c.Runs = append(c.Runs, run)
	}
	c.trim()
	return matched
}

func (c *catalog) trim() {
	completed := 0
	for _, r := range c.Runs {
		if r.State != Queued && r.State != Starting {
			completed++
		}
	}
	c.Runs = slices.DeleteFunc(c.Runs, func(r Run) bool {
		if r.State == Queued || r.State == Starting || completed <= historyLimit {
			return false
		}
		completed--
		return true
	})
}

// Claim reserves exactly one submission across replicas. Never replay a
// submission after a crash: a queue acknowledgment could have been lost.
func (l Library) Claim(ctx context.Context) (Run, bool, error) {
	var claimed Run
	err := l.change(ctx, func(c *catalog) error {
		claimed = Run{}
		now := time.Now().UTC()
		changed := false
		for i := range c.Runs {
			r := &c.Runs[i]
			if r.State == Starting && r.Started != nil && now.Sub(*r.Started) > 5*time.Minute {
				r.State, r.Reason = Unknown, "interrupted"
				changed = true
			}
			if r.State != Queued {
				continue
			}
			changed = true
			if !slices.Contains(c.Rules, r.Rule) || !r.Rule.Enabled {
				r.State, r.Reason = Skipped, "rule_changed"
				continue
			}
			file, ok := c.Entries[r.FileID]
			if !ok || file.Kind == Folder || file.Format != r.Rule.Source ||
				(r.Rule.FolderID != "" && r.Rule.FolderID != file.FolderID) {
				r.State, r.Reason = Skipped, "file_changed"
				continue
			}
			r.State, r.Started = Starting, &now
			claimed = *r
			break
		}
		if !changed {
			return errIdle
		}
		c.trim()
		return nil
	})
	if errors.Is(err, errIdle) {
		return Run{}, false, nil
	}
	if err != nil {
		return Run{}, false, err
	}
	return claimed, claimed.ID != "", nil
}

func (l Library) Finish(ctx context.Context, id, state, reason, jobID string) error {
	return l.change(ctx, func(c *catalog) error {
		for i := range c.Runs {
			r := &c.Runs[i]
			if r.ID != id {
				continue
			}
			if r.State != Starting {
				return ErrConflict
			}
			r.State, r.Reason, r.JobID = state, reason, jobID
			c.trim()
			return nil
		}
		return ErrMissing
	})
}
