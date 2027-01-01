package antivirus

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"io"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/tileforge/octoconv/internal/jobs"
	"github.com/tileforge/octoconv/internal/workerproto"
)

type Store interface {
	Upload(context.Context, string, io.Reader, int64, string) error
	Download(context.Context, string) (io.ReadCloser, error)
	Remove(context.Context, string) error
}

type Queue struct {
	pool    *pgxpool.Pool
	catalog *workerproto.Repo
	jobs    *jobs.Repo
	store   Store
	slots   chan struct{}
}

func NewQueue(pool *pgxpool.Pool, store Store, repo *jobs.Repo) *Queue {
	return &Queue{pool: pool, catalog: workerproto.NewRepo(pool), store: store, jobs: repo, slots: make(chan struct{}, 4)}
}

func stageKey(id uuid.UUID) string { return "scan-staging/" + id.String() }

func (q *Queue) Scan(parent context.Context, in Input) (report Report) {
	start := time.Now().UTC()
	report = Report{Checked: start, Engine: "clamav", Verdict: Error, Reason: "unavailable"}
	select {
	case q.slots <- struct{}{}:
		defer func() { <-q.slots }()
	default:
		report.Reason = "busy"
		return
	}
	ctx, cancel := context.WithTimeout(parent, workerproto.ScanAttemptSeconds*time.Second)
	defer cancel()
	id := uuid.New()
	// Commit a cleanup record before staging anything. A crash or loss of
	// connectivity can then be recovered by any Core replica.
	if _, err := q.pool.Exec(ctx, "INSERT INTO antivirus_reports(id,client_id) VALUES($1,$2)", id, in.Client); err != nil {
		return
	}
	report.ID = id
	staged, submitted := false, false
	defer func() {
		finish, stop := context.WithTimeout(context.WithoutCancel(parent), 5*time.Second)
		defer stop()
		if submitted && report.Verdict == Error {
			_ = q.jobs.Cancel(finish, id)
		}
		removed := !staged || q.store.Remove(finish, stageKey(id)) == nil
		if !removed && report.Verdict == Clean {
			report.Verdict, report.Reason = Error, "cleanup_pending"
		}
		if report.Duration == 0 {
			report.Duration = time.Since(start).Milliseconds()
		}
		data, err := json.Marshal(report)
		if err == nil {
			_, err = q.pool.Exec(finish, `UPDATE antivirus_reports SET report=$2::jsonb,
     removed_at=CASE WHEN $3 THEN now() END WHERE id=$1`, id, string(data), removed)
		}
		if err != nil && report.Verdict == Clean {
			report.Verdict, report.Reason = Error, "report_unavailable"
		}
	}()
	if in.Size <= 0 || in.Size > MaxBytes {
		report.Verdict, report.Reason = Incomplete, "size_limit"
		return
	}
	match, ready, err := q.catalog.Lookup(ctx, "scan", "file", "json")
	if err != nil || !ready || !match.MatchesAntivirus() {
		return
	}
	h := sha256.New()
	if _, err := io.CopyN(h, io.NewSectionReader(in.File, 0, in.Size), in.Size); err != nil {
		report.Reason = "read_failed"
		return
	}
	digest := hex.EncodeToString(h.Sum(nil))
	params := map[string]any{"digest": digest, "scope": in.Client.String(), "policy": in.Policy}
	if workerproto.ValidateParameters(match.ParameterSchema, params) != nil {
		return
	}
	opts, err := json.Marshal(params)
	if err != nil {
		return
	}
	staged = true
	err = q.store.Upload(
		ctx, stageKey(id), io.NewSectionReader(in.File, 0, in.Size), in.Size, "application/octet-stream",
	)
	if err != nil {
		report.Reason = "staging_failed"
		return
	}
	if err = q.enqueue(ctx, id, in.Size, opts); err != nil {
		return
	}
	submitted = true
	tick := time.NewTicker(175 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			report.Reason = "timeout"
			return
		case <-tick.C:
			var status, key string
			err = q.pool.QueryRow(ctx, `SELECT j.status,COALESCE(o.object_key,'')
    FROM jobs j LEFT JOIN job_outputs o ON o.job_id=j.id AND o.ordinal=0 AND o.role='primary'
    WHERE j.id=$1 AND j.operation='scan' AND j.client_id IS NULL`, id).Scan(&status, &key)
			if err != nil {
				return
			}
			switch status {
			case "queued", "active":
				continue
			case "done":
				result, valid := q.read(ctx, key, digest)
				if !valid {
					report.Reason = "invalid_report"
					return
				}
				report = result
				report.ID = id
				return
			default:
				report.Reason = "worker_failed"
				return
			}
		}
	}
}

// A scan has no customer-facing job owner. Only its separate receipt is
// addressable by the authenticated client. It never runs on a conversion role.
func (q *Queue) enqueue(ctx context.Context, id uuid.UUID, size int64, options []byte) error {
	return pgx.BeginFunc(ctx, q.pool, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `INSERT INTO jobs
   (id,operation,engine,status,source_format,target_format,options,
    capability_id,capability_version,dispatch_owner,protocol_deadline)
   VALUES($1,'scan','antivirus','queued','file','json',$2::jsonb,$3,1,'protocol',now()+make_interval(secs=>$4))`,
			id, string(options), workerproto.AntivirusCapability, workerproto.ScanAttemptSeconds)
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `INSERT INTO job_inputs(job_id,ordinal,object_key,filename,format,size_bytes,content_type)
    VALUES($1,0,$2,'input.bin','file',$3,'application/octet-stream')`, id, stageKey(id), size)
		return err
	})
}

func (q *Queue) read(ctx context.Context, key, digest string) (Report, bool) {
	if key == "" {
		return Report{}, false
	}
	src, err := q.store.Download(ctx, key)
	if err != nil {
		return Report{}, false
	}
	defer src.Close()
	raw, err := io.ReadAll(io.LimitReader(src, 4097))
	if err != nil || len(raw) > 4096 {
		return Report{}, false
	}
	return checkReport(raw, digest)
}

func checkReport(raw []byte, digest string) (Report, bool) {
	var data struct {
		Report
		Digest string `json:"digest"`
	}
	if jsonv2.Unmarshal(raw, &data, jsonv2.RejectUnknownMembers(true)) != nil || data.Digest != digest || data.Engine != "clamav" {
		return Report{}, false
	}
	r := data.Report
	if r.Checked.IsZero() || r.Duration < 0 {
		return Report{}, false
	}
	switch r.Verdict {
	case Clean:
		if r.Reason != "" || r.Signature != "" || r.EngineVersion == "" || r.DatabaseVersion <= 0 || r.Updated == nil {
			return Report{}, false
		}
		if age := time.Since(*r.Updated); age > MaxAge || age < -5*time.Minute {
			r.Verdict, r.Reason = Incomplete, "stale_database"
		}
	case Detected, Incomplete, Error:
	default:
		return Report{}, false
	}
	return r, true
}

func (q *Queue) Report(ctx context.Context, owner, id uuid.UUID) (Report, error) {
	var raw []byte
	err := q.pool.QueryRow(ctx, `SELECT report FROM antivirus_reports WHERE client_id=$1 AND id=$2
 AND report IS NOT NULL AND created_at>now()-interval '7 days'`, owner, id).Scan(&raw)
	if err != nil {
		return Report{}, err
	}
	var report Report
	if json.Unmarshal(raw, &report) != nil {
		return Report{}, errors.New("invalid scan report")
	}
	return report, nil
}
