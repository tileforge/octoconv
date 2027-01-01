package notifications

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/tileforge/octoconv/internal/backups"
)

type monitorState struct {
	seen                   time.Time
	latest                 *time.Time
	hours                  int
	daily, failed, offline bool
}

// SetBackupMonitor must run before the notification scanner starts.
func (s *Store) SetBackupMonitor(snapshot func() backups.Snapshot) { s.backup = snapshot }

func backupConditions(now time.Time, m monitorState) []condition {
	late := m.latest == nil || !m.latest.After(now.Add(-time.Duration(m.hours)*time.Hour))
	return []condition{
		{kind: "backup_failed", source: "storage", threshold: 1, breach: m.failed},
		{kind: "backup_stale", source: "storage", threshold: m.hours, breach: late, sample: Sample{Oldest: m.latest}},
		// A planned snapshot can stop Core for several minutes. Start the
		// grace period when Core actually observes a disconnected manager.
		{kind: "backup_offline", source: "storage", threshold: 2, delay: 2, breach: (m.daily || m.hours > 0) && m.offline, sample: Sample{Oldest: &m.seen}},
	}
}

func (s *Store) scanBackups(ctx context.Context, tx pgx.Tx, now time.Time, prev map[key]current) error {
	if s.backup == nil {
		return nil
	}
	status := s.backup()
	var m monitorState
	if status.Online {
		m = monitorState{seen: now, hours: status.Policy.MaxAge, daily: status.Policy.Daily, failed: status.Failed}
		if status.Latest > 0 {
			latest := time.Unix(status.Latest, 0).UTC()
			m.latest = &latest
		}
		_, err := tx.Exec(ctx, `INSERT INTO standalone_backup_monitor
      (seen_at,latest_at,max_age_hours,daily,failed) VALUES($1,$2,$3,$4,$5)
      ON CONFLICT(singleton) DO UPDATE SET seen_at=excluded.seen_at,latest_at=excluded.latest_at,
      max_age_hours=excluded.max_age_hours,daily=excluded.daily,failed=excluded.failed`,
			m.seen, m.latest, m.hours, m.daily, m.failed)
		if err != nil {
			return err
		}
	} else {
		m.offline = true
		err := tx.QueryRow(ctx, `SELECT seen_at,latest_at,max_age_hours,daily,failed FROM standalone_backup_monitor WHERE singleton`).
			Scan(&m.seen, &m.latest, &m.hours, &m.daily, &m.failed)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
	}
	for _, c := range backupConditions(now, m) {
		if _, err := update(ctx, tx, prev, c); err != nil {
			return err
		}
	}
	return nil
}
