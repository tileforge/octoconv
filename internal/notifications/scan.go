package notifications

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

type Storage interface{ CheckBucket(context.Context) error }

type observation struct {
	Worker             uuid.UUID
	Capability, Engine string
	Ready, Draining    int
	Expires            *time.Time
	Queued             int
	Oldest             *time.Time
	Failed, Finished   int
	CPU                *float64
}

// One row per enabled role. Queue age starts over on resume, retry or
// workflow step change. Disabled and revoked identities are excluded.
const observations = `WITH live AS (
 SELECT worker_id,count(*) FILTER(WHERE drain_at IS NULL) AS ready,
  count(*) FILTER(WHERE drain_at IS NOT NULL) AS draining,
  min(cert_expires_at) FILTER(WHERE drain_at IS NULL) AS expires
 FROM worker_sessions s WHERE closed_at IS NULL AND expires_at>now() AND (cert_expires_at IS NULL OR cert_expires_at>now())
 AND coalesce(last_heartbeat_at,opened_at)>=now()-interval '30 seconds'
 AND NOT EXISTS (
   SELECT 1 FROM worker_identities wi JOIN worker_capabilities wc USING(worker_id)
   WHERE wi.worker_id=s.worker_id AND wc.id IN ('octoconv.convert.docparse','octoconv.storyboard.av','octoconv.pdf.document','octoconv.template.document','octoconv.compare.cad','octoconv.compare.caddraw','octoconv.repair.cad','octoconv.drawing.cad','octoconv.fingerprint.cad','octoconv.optimize.av','octoconv.optimize.image','octoconv.optimize.document','octoconv.cutout.image','octoconv.diagram.document','octoconv.tabular.document','octoconv.searchable.ocr','octoconv.scan.antivirus')
   AND s.manifest_sha256 IS DISTINCT FROM wi.manifest_sha256
 )
 GROUP BY worker_id
), waiting AS (
 SELECT capability_id,capability_version,count(*) AS queued,
  min(greatest(coalesce(queued_since,created_at),not_before)) AS oldest
 FROM jobs WHERE status='queued' AND dispatch_owner='protocol' AND NOT queue_paused
 AND protocol_deadline>now() AND (not_before IS NULL OR not_before<=now())
 AND (workflow_snapshot_id IS NULL OR step_id IS NOT NULL)
 GROUP BY capability_id,capability_version
), outcomes AS (
 SELECT capability_id,capability_version,count(*) AS finished,
  count(*) FILTER(WHERE status='failed') AS failed
 FROM jobs WHERE dispatch_owner='protocol' AND status IN ('done','failed')
 AND finished_at>=now()-interval '10 minutes' AND finished_at<=now()
 GROUP BY capability_id,capability_version
), usage AS (
 SELECT worker_id,round(avg(cpu_percent)::numeric,1)::float8 AS cpu
 FROM worker_usage_minutes WHERE minute>=date_trunc('minute',now())-interval '5 minutes'
 AND minute<date_trunc('minute',now()) AND cpu_percent IS NOT NULL
 GROUP BY worker_id HAVING count(*)=5
)
SELECT i.worker_id,c.id,coalesce(c.legacy_engine,CASE WHEN c.id='octoconv.convert.imagepdf' THEN 'image'
             WHEN c.id='octoconv.convert.docparse' THEN 'document' ELSE '' END),
 coalesce(l.ready,0),coalesce(l.draining,0),l.expires,coalesce(w.queued,0),w.oldest,coalesce(o.failed,0),
 coalesce(o.finished,0),u.cpu
FROM worker_identities i JOIN worker_capabilities c USING(worker_id)
LEFT JOIN live l ON l.worker_id=i.worker_id
LEFT JOIN waiting w ON w.capability_id=c.id AND w.capability_version=c.version
LEFT JOIN outcomes o ON o.capability_id=c.id AND o.capability_version=c.version
LEFT JOIN usage u ON u.worker_id=i.worker_id
WHERE i.dispatch_enabled AND NOT i.operator_paused AND NOT i.installer_paused AND i.revoked_at IS NULL`

type condition struct {
	worker                           uuid.UUID
	capability, engine, kind, source string
	threshold                        int
	breach                           bool
	delay                            int
	sample                           Sample
	unknown                          bool
}

func conditions(now time.Time, r Rules, rows []observation) []condition {
	var list []condition
	for _, o := range rows {
		if o.Ready == 0 && o.Draining > 0 {
			continue
		}
		add := func(kind, source string, limit int, breach bool, delay int, sample Sample, unknown bool) {
			list = append(list, condition{o.Worker, o.Capability, o.Engine, kind, source, limit, breach, delay, sample, unknown})
		}
		add("offline", "workers", r.Offline, o.Ready == 0, r.Offline, Sample{Ready: o.Ready, Queued: o.Queued}, false)
		add("queue", "queue", r.Queue, o.Oldest != nil && now.Sub(*o.Oldest) >= time.Duration(r.Queue)*time.Minute, 0, Sample{Queued: o.Queued, Oldest: o.Oldest}, false)
		add("errors", "monitoring", r.Errors, o.Failed*100 >= r.Errors*o.Finished, 0, Sample{Failed: o.Failed, Finished: o.Finished}, o.Finished < 5)
		add("cpu", "monitoring", r.CPU, o.CPU != nil && *o.CPU >= float64(r.CPU), 0, Sample{CPU: o.CPU}, o.CPU == nil || o.Ready == 0)
		add("certificate", "workers", r.Certificate, o.Expires != nil && o.Expires.Sub(now) <= time.Duration(r.Certificate)*24*time.Hour, 0, Sample{Expires: o.Expires}, o.Expires == nil)
	}
	return list
}

type key struct {
	Worker uuid.UUID
	Kind   string
}
type current struct {
	Worker    uuid.UUID
	Kind      string
	ID        uuid.UUID
	Open      bool
	Threshold int
}

// Pending rows are private until the configured duration has elapsed.
// Refresh facts in place. Only a new incident or closure bumps the inbox.
func update(ctx context.Context, tx pgx.Tx, prev map[key]current, c condition) (bool, error) {
	k := key{c.worker, c.kind}
	p, found := prev[k]
	delete(prev, k)
	if c.threshold == 0 || c.unknown || !c.breach {
		if !found {
			return false, nil
		}
		reason := "recovered"
		switch {
		case c.threshold == 0 || c.threshold != p.Threshold:
			reason = "rule"
		case c.unknown:
			reason = "no_data"
		}
		return false, closeIncident(ctx, tx, p, reason)
	}
	if !found {
		err := tx.QueryRow(ctx, `INSERT INTO notification_incidents(worker_id,kind,capability,engine,source,threshold,initial,sample)
        VALUES($1,$2,$3,$4,$5,$6,$7,$7) RETURNING id`, c.worker, c.kind, c.capability, c.engine, c.source, c.threshold, c.sample).Scan(&p.ID)
		if err != nil {
			return false, err
		}
	}
	if !p.Open {
		result, err := tx.Exec(ctx, `UPDATE notification_incidents SET opened_at=now(),changed_at=now(),
       version=nextval('notification_version'),sample=$2,threshold=$3
       WHERE id=$1 AND started_at<=now()-make_interval(mins=>$4)`, p.ID, c.sample, c.threshold, c.delay)
		return result.RowsAffected() == 1, err
	}
	_, err := tx.Exec(ctx, `UPDATE notification_incidents SET changed_at=now(),sample=$2,threshold=$3
    WHERE id=$1 AND (sample<>$2 OR threshold<>$3)`, p.ID, c.sample, c.threshold)
	return false, err
}

func closeIncident(ctx context.Context, tx pgx.Tx, p current, reason string) error {
	if !p.Open {
		_, err := tx.Exec(ctx, `DELETE FROM notification_incidents WHERE id=$1`, p.ID)
		return err
	}
	_, err := tx.Exec(ctx, `UPDATE notification_incidents SET closed_at=now(),reason=$2,
    version=nextval('notification_version') WHERE id=$1`, p.ID, reason)
	return err
}

// Lock the singleton before reading signals. checked_at keeps replicas
// with staggered tickers from doing the same work more than once a cycle.
func (s *Store) Scan(parent context.Context, storage Storage) error {
	ctx, cancel := context.WithTimeout(parent, 6*time.Second)
	defer cancel()
	var offline []condition
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		r, err := scanRules(tx.QueryRow(ctx, ruleSQL+` AND (checked_at IS NULL OR checked_at<=now()-interval '12 seconds')
     FOR UPDATE SKIP LOCKED`))
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		var now time.Time
		if err = tx.QueryRow(ctx, `UPDATE notification_rules SET checked_at=now() WHERE singleton RETURNING checked_at`).Scan(&now); err != nil {
			return err
		}
		// Scan holds the rule lock until commit. No other scanner can
		// publish a version between this watermark and event capture.
		var before int64
		if s.hook != nil {
			if err = tx.QueryRow(ctx, `SELECT coalesce(max(version),0) FROM notification_incidents`).Scan(&before); err != nil {
				return err
			}
		}
		prev := map[key]current{}
		rows, err := tx.Query(ctx, `SELECT worker_id,kind,id,opened_at IS NOT NULL,threshold
    FROM notification_incidents WHERE closed_at IS NULL`)
		if err != nil {
			return err
		}
		currentRows, err := pgx.CollectRows(rows, pgx.RowToStructByPos[current])
		if err != nil {
			return err
		}
		for _, p := range currentRows {
			prev[key{p.Worker, p.Kind}] = p
		}
		rows, err = tx.Query(ctx, observations)
		if err != nil {
			return err
		}
		roles, err := pgx.CollectRows(rows, pgx.RowToStructByPos[observation])
		if err != nil {
			return err
		}
		for _, c := range conditions(now, r, roles) {
			opened, err := update(ctx, tx, prev, c)
			if err != nil {
				return err
			}
			if opened && c.kind == "offline" && s.offline != nil {
				offline = append(offline, c)
			}
		}
		failed := false
		if r.Storage > 0 {
			probe, stop := context.WithTimeout(ctx, 2*time.Second)
			failed = storage.CheckBucket(probe) != nil
			stop()
		}
		if _, err = update(ctx, tx, prev, condition{kind: "storage", source: "storage", threshold: r.Storage, delay: r.Storage, breach: failed}); err != nil {
			return err
		}
		if err := s.scanBackups(ctx, tx, now, prev); err != nil {
			return err
		}
		for _, p := range prev {
			if err = closeIncident(ctx, tx, p, "inactive"); err != nil {
				return err
			}
		}
		if s.hook != nil {
			return s.hook.capture(ctx, tx, before)
		}
		return nil
	})
	if err == nil {
		for _, c := range offline {
			s.offline(c.engine, c.capability)
		}
	}
	return err
}

// Expire runs independently of monitoring so a disabled operator workspace
// or failed scan cannot prevent closed events and read markers aging out.
func (s *Store) Expire(parent context.Context) error {
	ctx, cancel := context.WithTimeout(parent, 3*time.Second)
	defer cancel()
	_, err := s.pool.Exec(ctx, `DELETE FROM notification_incidents WHERE id IN
       (SELECT id FROM notification_incidents WHERE closed_at<now()-interval '30 days'
       ORDER BY closed_at LIMIT 200 FOR UPDATE SKIP LOCKED)`)
	if err != nil {
		return err
	}
	_, err = s.pool.Exec(ctx, `DELETE FROM notification_outbox WHERE version IN
     (SELECT version FROM notification_outbox WHERE expires_at<=now() ORDER BY expires_at LIMIT 200 FOR UPDATE SKIP LOCKED)`)
	return err
}
