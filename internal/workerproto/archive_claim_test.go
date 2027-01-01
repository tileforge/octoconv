package workerproto

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/tileforge/octoconv/internal/storage"
)

func TestArchiveClaimPresignsEveryStoredInput(t *testing.T) {
	t.Run("proposed", func(t *testing.T) {
		assertArchivePackClaim(t, archiveClaimManifest(t))
	})
	t.Run("standalone", func(t *testing.T) {
		raw, err := os.ReadFile("../../cmd/standalone/manifests/manifest-archive-zip.json")
		if err != nil {
			t.Fatal(err)
		}
		assertArchivePackClaim(t, raw)
	})
}

func assertArchivePackClaim(t *testing.T, manifest []byte) {
	t.Helper()
	ln := startWorkerListener(t)
	clearArchiveClaimJobs(t, ln.pool)
	live := ln.hello(t, manifest)
	jobID := insertArchiveClaimJob(t, ln.pool, []claimInput{
		{ordinal: 0, filename: "a.txt", format: "txt"},
		{ordinal: 1, filename: "b.txt", format: "txt"},
	})

	status, resp := pullOnce(t, live, 1)
	if status != http.StatusOK {
		t.Fatalf("pull status %d", status)
	}
	assignment := decodeOneAssignment(t, resp)
	assertArchiveAssignment(t, assignment, manifest)
	if got, err := jsonUUID(assignment["job_id"]); err != nil || got != jobID {
		t.Fatalf("assigned job %v %v", got, err)
	}
	var inputs []fileLink
	if err := json.Unmarshal(assignment["inputs"], &inputs); err != nil {
		t.Fatalf("inputs: %v", err)
	}
	if len(inputs) != 2 {
		t.Fatalf("inputs %d", len(inputs))
	}
	first := storage.InputKey(jobID, 0, "a.txt")
	second := storage.InputKey(jobID, 1, "b.txt")
	if inputs[0].Role != "source" || inputs[0].Ordinal != 0 ||
		inputs[0].Format != "txt" || inputs[0].Href != fileLinkURL("GET", first) {
		t.Fatalf("source zero %+v", inputs[0])
	}
	if inputs[1].Role != "source" || inputs[1].Ordinal != 1 ||
		inputs[1].Format != "txt" || inputs[1].Href != fileLinkURL("GET", second) {
		t.Fatalf("source one %+v", inputs[1])
	}
	var params struct {
		Paths []string `json:"paths"`
	}
	if err := json.Unmarshal(assignment["parameters"], &params); err != nil {
		t.Fatalf("parameters: %v body=%s", err, assignment["parameters"])
	}
	if len(params.Paths) != 2 || params.Paths[0] != "docs/a.txt" || params.Paths[1] != "b.txt" {
		t.Fatalf("paths %#v", params.Paths)
	}
}

func archiveClaimManifest(t *testing.T) []byte {
	t.Helper()
	return readPositiveFixture(t, "manifest-archive-zip.json")
}

func assertArchiveAssignment(t *testing.T, assignment map[string]json.RawMessage, manifest []byte, names ...string) {
	t.Helper()
	approved, err := parseManifest(manifest)
	if err != nil {
		t.Fatal(err)
	}
	if id, err := jsonString(assignment["capability_id"]); err != nil || id != approved.id || string(assignment["capability_version"]) != "1" {
		t.Fatalf("archive capability %s v%s", id, assignment["capability_version"])
	}
	var params map[string]any
	if err := json.Unmarshal(assignment["parameters"], &params); err != nil {
		t.Fatal(err)
	}
	if err := ValidateParameters(approved.schema, params); err != nil {
		t.Fatalf("archive assignment parameters: %v", err)
	}
	var inputs, outputs []fileLink
	if err := json.Unmarshal(assignment["inputs"], &inputs); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(assignment["outputs"], &outputs); err != nil {
		t.Fatal(err)
	}
	for i, in := range inputs {
		if in.Role != "source" || in.Ordinal != i || in.Href == "" {
			t.Fatalf("archive input %d: %+v", i, in)
		}
	}
	count, format := 1, "zip"
	if paths, pack := params["paths"].([]any); pack {
		if len(names) != 0 || len(inputs) != len(paths) {
			t.Fatalf("pack paths %v, inputs %+v", paths, inputs)
		}
	} else {
		if len(inputs) != 1 || inputs[0].Format != "zip" {
			t.Fatalf("unpack inputs %+v", inputs)
		}
		ex, ok, err := parseExtraction(assignment["parameters"])
		if err != nil || !ok {
			t.Fatalf("unpack parameters %s: %v", assignment["parameters"], err)
		}
		count, format = len(ex.Entries), ex.Source
		if len(names) > 0 {
			if len(names) != count {
				t.Fatalf("unpack entries %+v, want %v", ex.Entries, names)
			}
			for i, name := range names {
				if ex.Entries[i].Name != name {
					t.Fatalf("unpack entry %d: got %q, want %q", i, ex.Entries[i].Name, name)
				}
			}
		}
	}
	attempt, err := jsonUUID(assignment["attempt_id"])
	if err != nil || len(outputs) != count {
		t.Fatalf("archive outputs %+v, want %d: %v", outputs, count, err)
	}
	for i, out := range outputs {
		want := fileLinkURL("PUT", storage.AttemptOutputKey(attempt, i))
		if out.Role != "primary" || out.Ordinal != i || out.Format != format || out.Href != want {
			t.Fatalf("archive output %d: %+v", i, out)
		}
	}
}

func insertArchiveClaimJob(t *testing.T, pool *pgxpool.Pool, parts []claimInput) uuid.UUID {
	t.Helper()
	id := uuid.New()
	_, err := pool.Exec(context.Background(), `
		INSERT INTO jobs (
			id, operation, engine, status, source_format, target_format,
			dispatch_owner, capability_id, capability_version, protocol_deadline,
			options, created_at
		) VALUES (
			$1, 'archive', 'archive', 'queued', 'files', 'zip',
			'protocol', 'octoconv.archive.zip', 1, now() + interval '1 hour',
			'{"paths":["docs/a.txt","b.txt"]}', $2
		)`, id, time.Now())
	if err != nil {
		t.Fatalf("insert job: %s", redactDB(err))
	}
	for _, part := range parts {
		_, err = pool.Exec(context.Background(), `
			INSERT INTO job_inputs (job_id, ordinal, object_key, filename, format, size_bytes)
			VALUES ($1, $2, $3, $4, $5, 4)`,
			id, part.ordinal, storage.InputKey(id, part.ordinal, part.filename), part.filename, part.format)
		if err != nil {
			t.Fatalf("insert input: %s", redactDB(err))
		}
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM worker_slot_holds WHERE job_id = $1`, id)
		_, _ = pool.Exec(context.Background(), `DELETE FROM jobs WHERE id = $1`, id)
	})
	return id
}

func clearArchiveClaimJobs(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	_, err := pool.Exec(context.Background(), `
		DELETE FROM worker_slot_holds
		WHERE job_id IN (SELECT id FROM jobs WHERE capability_id = 'octoconv.archive.zip')`)
	if err != nil {
		t.Fatalf("clear holds: %s", redactDB(err))
	}
	_, err = pool.Exec(context.Background(), `DELETE FROM jobs WHERE capability_id = 'octoconv.archive.zip'`)
	if err != nil {
		t.Fatalf("clear jobs: %s", redactDB(err))
	}
}
