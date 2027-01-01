package workerproto

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"math/big"
	"regexp"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/tileforge/octoconv/internal/audit"
	"github.com/tileforge/octoconv/internal/jobs"
)

var hex64 = regexp.MustCompile(`^[0-9a-f]{64}$`)

var errSessionNotFound = errors.New("session not found")

// NewSessionToken reads 32 CSPRNG bytes and returns the lowercase hex wire
// token plus the hex SHA-256 of those raw bytes.
func NewSessionToken() (string, string, error) {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", "", fmt.Errorf("mint session token: %w", err)
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(raw), hex.EncodeToString(sum[:]), nil
}

// HashToken returns the hex SHA-256 of the raw bytes of a 64-character
// lowercase hex session token.
func HashToken(wire string) (string, error) {
	if !hex64.MatchString(wire) {
		return "", errors.New("bad session token")
	}
	raw, err := hex.DecodeString(wire)
	if err != nil || len(raw) != 32 {
		return "", errors.New("bad session token")
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:]), nil
}

type storedSession struct {
	ManifestSHA string
	ID          uuid.UUID
	WorkerID    uuid.UUID
	Closed      bool
	Expired     bool
}

type newSession struct {
	CertExpires *time.Time
	Predecessor string
	ManifestSHA string
	ID          uuid.UUID
	WorkerID    uuid.UUID
	TokenHash   string
	Serial      string
	IssuerSHA   string
	FreeSlots   int
}

func (r *Repo) openSession(ctx context.Context, s newSession) error {
	return pgx.BeginFunc(ctx, r.pool, func(tx pgx.Tx) error {
		if err := lockSessionAdmission(ctx, tx, s.WorkerID); err != nil {
			return err
		}
		if s.Predecessor == "" {
			err := tx.QueryRow(ctx, `SELECT previous_serial FROM worker_certificate_renewals
				WHERE worker_id=$1 AND issuer_sha256=$2 AND next_serial=$3`,
				s.WorkerID, s.IssuerSHA, s.Serial).Scan(&s.Predecessor)
			if err != nil && !errors.Is(err, pgx.ErrNoRows) {
				return fmt.Errorf("lookup renewal: %w", err)
			}
		}
		// Retire the previous leaf and close only its sessions in the
		// same transaction. If admission fails the old serial stays usable.
		if s.Predecessor != "" {
			if err := retireSerial(ctx, tx, s.WorkerID, s.IssuerSHA, s.Predecessor); err != nil {
				return err
			}
		}
		tag, err := tx.Exec(ctx, `
        INSERT INTO worker_sessions (
			id, worker_id, token_hash, cert_serial_decimal, issuer_sha256, free_slots, manifest_sha256, expires_at, cert_expires_at
		)
		SELECT $1, worker_id, $3, $4, $5, $6, $7, now() + interval '86400 seconds', $8
		FROM worker_identities WHERE worker_id = $2 AND revoked_at IS NULL
        AND NOT EXISTS (SELECT 1 FROM worker_certificate_denylist
            WHERE serial_decimal=$4 AND issuer_sha256=$5)
        FOR SHARE`,
			s.ID, s.WorkerID, s.TokenHash, s.Serial, s.IssuerSHA, s.FreeSlots, s.ManifestSHA, s.CertExpires,
		)
		if err != nil {
			return fmt.Errorf("insert session: %w", err)
		}
		if tag.RowsAffected() == 0 {
			return ErrWorkerNotFound
		}
		return nil
	})
}

func retireSerial(ctx context.Context, tx pgx.Tx, id uuid.UUID, issuer, serial string) error {
	tag, err := tx.Exec(ctx, `INSERT INTO worker_certificate_denylist (issuer_sha256,serial_decimal,worker_id)
        VALUES ($1,$2,$3) ON CONFLICT DO NOTHING`, issuer, serial, id)
	if err != nil || tag.RowsAffected() == 0 {
		return err
	}
	_, err = tx.Exec(ctx, `UPDATE worker_sessions SET closed_at=now()
        WHERE worker_id=$1 AND issuer_sha256=$2 AND cert_serial_decimal=$3 AND closed_at IS NULL`, id, issuer, serial)
	return err
}

// Gate concurrent HELLOs while enumerating sessions for revocation. Pulls
// never take this lock. They lock session rows before the identity row.
func lockSessionAdmission(ctx context.Context, tx pgx.Tx, id uuid.UUID) error {
	_, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('octoconv.worker.session/' || $1::uuid::text, 0))`, id)
	return err
}

func (r *Repo) closeSession(ctx context.Context, id uuid.UUID) error {
	return pgx.BeginFunc(ctx, r.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `
			UPDATE worker_sessions
			SET closed_at = COALESCE(closed_at, now())
			WHERE id = $1`, id); err != nil {
			return fmt.Errorf("close session: %w", err)
		}
		if _, err := tx.Exec(ctx, `DELETE FROM worker_request_dedup WHERE session_id = $1`, id); err != nil {
			return fmt.Errorf("delete dedup: %w", err)
		}
		return nil
	})
}

func (r *Repo) attemptTokenHash(ctx context.Context, attemptID uuid.UUID) (string, bool, error) {
	var hash string
	err := r.pool.QueryRow(ctx, `
		SELECT token_hash FROM worker_attempt_credentials WHERE attempt_id = $1`, attemptID).Scan(&hash)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("read attempt credential: %w", err)
	}
	return hash, true, nil
}

func (r *Repo) sessionByHash(ctx context.Context, tokenHash string) (storedSession, error) {
	var s storedSession
	err := r.pool.QueryRow(ctx, `
		SELECT id, worker_id, closed_at IS NOT NULL, expires_at <= now(), COALESCE(manifest_sha256, '')
		FROM worker_sessions
		WHERE token_hash = $1`, tokenHash).Scan(&s.ID, &s.WorkerID, &s.Closed, &s.Expired, &s.ManifestSHA)
	if errors.Is(err, pgx.ErrNoRows) {
		return storedSession{}, errSessionNotFound
	}
	if err != nil {
		return storedSession{}, fmt.Errorf("read session: %w", err)
	}
	return s, nil
}

type approvedManifest struct {
	digest          string
	requireCADBuild bool
}

func (r *Repo) approvedManifest(ctx context.Context, workerID uuid.UUID) (approvedManifest, error) {
	var approved approvedManifest
	err := r.pool.QueryRow(ctx, `
		SELECT manifest_sha256, EXISTS(
			SELECT 1 FROM worker_capabilities WHERE worker_id = $1 AND id = 'octoconv.render.cad' AND version >= 3
		) FROM worker_identities WHERE worker_id = $1 AND revoked_at IS NULL`, workerID).Scan(&approved.digest, &approved.requireCADBuild)
	if errors.Is(err, pgx.ErrNoRows) {
		return approvedManifest{}, nil
	}
	if err != nil {
		return approvedManifest{}, fmt.Errorf("read identity: %w", err)
	}
	return approved, nil
}

func (r *Repo) identityExists(ctx context.Context, workerID uuid.UUID) (bool, error) {
	var exists bool
	err := r.pool.QueryRow(ctx, `
		SELECT EXISTS(SELECT 1 FROM worker_identities WHERE worker_id = $1 AND revoked_at IS NULL)`, workerID).Scan(&exists)
	if err != nil {
		return false, fmt.Errorf("identity exists: %w", err)
	}
	return exists, nil
}

// RevokeIdentity denylists the certificate and closes every session for that worker.
func (r *Repo) RevokeIdentity(ctx context.Context, workerID uuid.UUID, serial *big.Int, issuerSHA256 string) error {
	if err := validateDenial(workerID, serial, issuerSHA256); err != nil {
		return err
	}
	return r.revoke(ctx, workerID, func(tx pgx.Tx) error {
		return insertDenylist(ctx, tx, workerID, serial, issuerSHA256)
	})
}

// RevokeWorker blocks all credentials for this UUID, including replacement
// certificates. Session admission is serialized with revocation.
func (r *Repo) RevokeWorker(ctx context.Context, workerID uuid.UUID) error {
	return r.revoke(ctx, workerID, func(tx pgx.Tx) error {
		// Keep denials for every observed certificate, including for older
		// servers that only understand serial-level revocation.
		if _, err := tx.Exec(ctx, `INSERT INTO worker_certificate_denylist (issuer_sha256,serial_decimal,worker_id)
            SELECT DISTINCT issuer_sha256,cert_serial_decimal,worker_id
            FROM worker_sessions WHERE worker_id=$1
            UNION SELECT issuer_sha256, previous_serial, worker_id FROM worker_certificate_renewals WHERE worker_id=$1
            UNION SELECT issuer_sha256, next_serial, worker_id FROM worker_certificate_renewals WHERE worker_id=$1
            ON CONFLICT DO NOTHING`, workerID); err != nil {
			return err
		}
		result, err := tx.Exec(ctx, `UPDATE worker_identities SET revoked_at=now()
    WHERE worker_id=$1 AND revoked_at IS NULL`, workerID)
		if err != nil {
			return fmt.Errorf("revoke worker: %w", err)
		}
		if result.RowsAffected() > 0 {
			return audit.Record(ctx, tx, audit.Event{Action: "worker.revoked", TargetID: &workerID})
		}
		var exists bool
		if err := tx.QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM worker_identities WHERE worker_id=$1)", workerID).Scan(&exists); err != nil {
			return err
		}
		if !exists {
			return ErrWorkerNotFound
		}
		return nil
	})
}

func (r *Repo) revoke(ctx context.Context, workerID uuid.UUID, deny func(pgx.Tx) error) error {
	return r.jobs.WithProtocolTx(ctx, func(tx *jobs.ProtocolTx) error {
		if err := lockSessionAdmission(ctx, tx, workerID); err != nil {
			return err
		}
		sessionRows, err := tx.Query(ctx, `
			SELECT id FROM worker_sessions
			WHERE worker_id = $1
			ORDER BY id
			FOR UPDATE`, workerID)
		if err != nil {
			return fmt.Errorf("lock worker sessions: %w", err)
		}
		for sessionRows.Next() {
		}
		if err := sessionRows.Err(); err != nil {
			sessionRows.Close()
			return fmt.Errorf("lock worker sessions: %w", err)
		}
		sessionRows.Close()
		if err := deny(tx); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
			UPDATE worker_sessions
			SET closed_at = COALESCE(closed_at, now())
			WHERE worker_id = $1`, workerID); err != nil {
			return fmt.Errorf("close worker sessions: %w", err)
		}
		jobRows, err := tx.Query(ctx, `
			SELECT DISTINCT h.job_id
			FROM worker_slot_holds h
			WHERE h.released_at IS NULL
			  AND h.job_id IS NOT NULL
			  AND h.session_id IN (SELECT id FROM worker_sessions WHERE worker_id = $1)
			ORDER BY h.job_id`, workerID)
		if err != nil {
			return fmt.Errorf("list revoked jobs: %w", err)
		}
		var lockedJobs []uuid.UUID
		for jobRows.Next() {
			var jobID uuid.UUID
			if err := jobRows.Scan(&jobID); err != nil {
				jobRows.Close()
				return fmt.Errorf("scan revoked job: %w", err)
			}
			lockedJobs = append(lockedJobs, jobID)
		}
		if err := jobRows.Err(); err != nil {
			jobRows.Close()
			return fmt.Errorf("list revoked jobs: %w", err)
		}
		jobRows.Close()
		for _, jobID := range lockedJobs {
			var locked uuid.UUID
			err := tx.QueryRow(ctx, `SELECT id FROM jobs WHERE id = $1 FOR UPDATE`, jobID).Scan(&locked)
			if errors.Is(err, pgx.ErrNoRows) {
				continue
			}
			if err != nil {
				return fmt.Errorf("lock revoked job: %w", err)
			}
		}
		rows, err := tx.Query(ctx, `
			UPDATE worker_slot_holds AS h
			SET state = 'canceled', released_at = now()
			WHERE h.released_at IS NULL
			  AND h.session_id IN (SELECT id FROM worker_sessions WHERE worker_id = $1)
			RETURNING h.job_id`, workerID)
		if err != nil {
			return fmt.Errorf("fence revoked holds: %w", err)
		}
		seen := map[uuid.UUID]struct{}{}
		var jobIDs []uuid.UUID
		for rows.Next() {
			var jobID *uuid.UUID
			if err := rows.Scan(&jobID); err != nil {
				rows.Close()
				return fmt.Errorf("scan revoked hold: %w", err)
			}
			if jobID == nil {
				continue
			}
			if _, ok := seen[*jobID]; ok {
				continue
			}
			seen[*jobID] = struct{}{}
			jobIDs = append(jobIDs, *jobID)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return fmt.Errorf("list revoked holds: %w", err)
		}
		rows.Close()
		for _, jobID := range jobIDs {
			if err := r.requeueRevokedJob(ctx, tx, jobID); err != nil {
				return err
			}
		}
		return nil
	})
}

func (r *Repo) requeueRevokedJob(ctx context.Context, tx *jobs.ProtocolTx, jobID uuid.UUID) error {
	var status string
	var retry bool
	err := tx.QueryRow(ctx, `
		SELECT j.status,
		       (SELECT count(*) FROM worker_slot_holds h
		        WHERE h.step_id = j.step_id
		          AND h.state = 'failed'
		          AND (j.manual_retry_at IS NULL OR h.released_at > j.manual_retry_at)) < 5
		       AND COALESCE(j.protocol_deadline > now(), false)
		FROM jobs j
		WHERE j.id = $1
		FOR UPDATE`, jobID).Scan(&status, &retry)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("lock revoked job: %w", err)
	}
	if status != jobs.StatusActive {
		return nil
	}
	if !retry {
		return r.jobs.FailProtocolIn(ctx, tx, jobID, "reconciler_exhausted", "protocol budget exhausted")
	}
	if _, err := tx.Exec(ctx, `
		UPDATE jobs
		SET status = 'queued', progress_pct = NULL, eta_seconds = NULL,
		    stage = NULL, stage_index = NULL, stage_count = NULL
		WHERE id = $1`, jobID); err != nil {
		return fmt.Errorf("requeue revoked job: %w", err)
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO job_events (job_id, from_status, to_status, detail)
		VALUES ($1, $2, $3, NULL)`, jobID, jobs.StatusActive, jobs.StatusQueued); err != nil {
		return fmt.Errorf("insert job_event: %w", err)
	}
	return nil
}

// DenylistSerial withdraws an entire replica, including pending replacements.
// Automatic retirement at HELLO only withdraws the predecessor.
func (r *Repo) DenylistSerial(ctx context.Context, workerID uuid.UUID, serial *big.Int, issuerSHA256 string) error {
	if err := validateDenial(workerID, serial, issuerSHA256); err != nil {
		return err
	}
	return pgx.BeginFunc(ctx, r.pool, func(tx pgx.Tx) error {
		if err := lockSessionAdmission(ctx, tx, workerID); err != nil {
			return err
		}
		if err := insertDenylist(ctx, tx, workerID, serial, issuerSHA256); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
			UPDATE worker_sessions SET closed_at=now()
			WHERE worker_id=$1 AND issuer_sha256=$2 AND closed_at IS NULL
				AND cert_serial_decimal IN (SELECT serial_decimal FROM worker_certificate_denylist
					WHERE worker_id=$1 AND issuer_sha256=$2)`, workerID, issuerSHA256); err != nil {
			return fmt.Errorf("close certificate sessions: %w", err)
		}
		return nil
	})
}

func validateDenial(workerID uuid.UUID, serial *big.Int, issuerSHA256 string) error {
	if workerID == uuid.Nil || serial == nil || issuerSHA256 == "" {
		return errors.New("deny certificate: missing certificate")
	}
	return nil
}

func insertDenylist(ctx context.Context, tx pgx.Tx, workerID uuid.UUID, serial *big.Int, issuerSHA256 string) error {
	tag, err := tx.Exec(ctx, `
		WITH replica AS (
			SELECT COALESCE((SELECT initial_serial FROM worker_certificate_renewals
				WHERE worker_id=$1 AND issuer_sha256=$3 AND next_serial=$2), $2) AS first
		), serials AS (
			SELECT first FROM replica
			UNION ALL
			SELECT next_serial FROM worker_certificate_renewals, replica
				WHERE worker_id=$1 AND issuer_sha256=$3 AND initial_serial=replica.first
		)
		INSERT INTO worker_certificate_denylist (issuer_sha256, serial_decimal, worker_id)
			SELECT $3, first, $1 FROM serials ON CONFLICT DO NOTHING`,
		workerID, serial.String(), issuerSHA256)
	if err != nil {
		return fmt.Errorf("deny replica: %w", err)
	}
	if tag.RowsAffected() > 0 {
		return audit.Record(ctx, tx, audit.Event{Action: "worker.certificate_revoked", TargetID: &workerID, Details: audit.Details{CertificateSerial: serial.String()}})
	}
	return nil
}

func (r *Repo) serialDenied(ctx context.Context, issuerSHA, serial string) (bool, error) {
	var denied bool
	err := r.pool.QueryRow(ctx, `
		SELECT EXISTS(
			SELECT 1 FROM worker_certificate_denylist
			WHERE issuer_sha256 = $1 AND serial_decimal = $2
		)`, issuerSHA, serial).Scan(&denied)
	if err != nil {
		return false, fmt.Errorf("read denylist: %w", err)
	}
	return denied, nil
}
