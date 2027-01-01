//go:build integration

package workerproto

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"
)

func TestPDFPullMovesPastIncompatibleJobs(t *testing.T) {
	ln := startWorkerListener(t)
	t.Cleanup(func() { resetWorkerState(t, ln.pool) })
	manifest, err := os.ReadFile("../../cmd/standalone/manifests/manifest-document-pdf.json")
	if err != nil {
		t.Fatal(err)
	}
	session := ln.hello(t, manifest)
	base := time.Now().Add(-time.Minute)
	var eligible string
	for i := 0; i <= 32; i++ {
		id := insertPullJob(t, ln.pool, pullJob{capability: PDFCapability, createdAt: base.Add(time.Duration(i) * time.Second)})
		angle := 270
		if i == 32 {
			angle = 90
			eligible = id.String()
		}
		_, err := ln.pool.Exec(t.Context(), `UPDATE jobs SET operation='pdf',engine='document',
    source_format='pdf',target_format='pdf',options=jsonb_build_object('action','rotate','angle',$2::int)
    WHERE id=$1`, id, angle)
		if err != nil {
			t.Fatal(err)
		}
		_, err = ln.pool.Exec(t.Context(), "UPDATE job_inputs SET format='pdf',filename='document.pdf' WHERE job_id=$1", id)
		if err != nil {
			t.Fatal(err)
		}
	}
	narrow := strings.Replace(string(manifest), "[90, 180, 270]", "[90]", 1)
	if err := ln.repo.Approve(t.Context(), session.workerID, []byte(narrow)); err != nil {
		t.Fatal(err)
	}
	session.manifest = []byte(narrow)
	current := helloAgain(t, session)
	status, body := pullOnce(t, current, 1)
	if status != 200 {
		t.Fatal(status)
	}
	assertEmptyPull(t, body)
	status, body = pullOnce(t, current, 1)
	var reply pullWire
	if status != 200 || json.Unmarshal(body, &reply) != nil || len(reply.Assignments) != 1 {
		t.Fatalf("compatible job blocked, status %d, assignments %d", status, len(reply.Assignments))
	}
	if reply.Assignments[0].JobID != eligible {
		t.Fatal("assigned incompatible job")
	}
	var pending int
	err = ln.pool.QueryRow(t.Context(), `SELECT count(*) FROM jobs WHERE capability_id=$1
 AND status='queued' AND not_before>now()`, PDFCapability).Scan(&pending)
	if err != nil || pending != 32 {
		t.Fatalf("deferred %d incompatible jobs: %v", pending, err)
	}
}
