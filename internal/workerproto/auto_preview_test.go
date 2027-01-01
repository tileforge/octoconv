package workerproto

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"testing"

	"github.com/tileforge/octoconv/internal/storage"
	"github.com/tileforge/octoconv/workerpreview/spec"
)

func TestOptionalConversionPreviews(t *testing.T) {
	for _, mode := range []string{"off", "partial", "malformed", "old worker"} {
		t.Run(mode, func(t *testing.T) {
			live := openHello(t)
			client := insertClient(t, live.pool)
			job := insertPullJob(t, live.pool, pullJob{clientID: &client})
			if mode != "off" {
				if _, err := live.pool.Exec(t.Context(), `UPDATE jobs SET preview='{"enabled":true,"sizes":[128,256,512],"format":"png"}' WHERE id=$1`, job); err != nil {
					t.Fatal(err)
				}
			}
			status, resp := pullOnce(t, live, 1)
			if status != 200 {
				t.Fatal(status)
			}
			a := decodeOneAssignment(t, resp)
			id, err := jsonUUID(a["attempt_id"])
			if err != nil {
				t.Fatal(err)
			}
			token, err := jsonString(a["attempt_token"])
			if err != nil {
				t.Fatal(err)
			}
			var e struct {
				Preview *spec.Plan `json:"preview"`
			}
			if mode == "off" {
				if a["extensions"] != nil {
					t.Fatal("unexpected preview plan")
				}
			} else if json.Unmarshal(a["extensions"], &e) != nil || e.Preview == nil || len(e.Preview.Links) != 3 || e.Preview.Links[0] != fileLinkURL("PUT", storage.AttemptOutputKey(id, 1)) {
				t.Fatal("plan")
			}
			primary := []byte("jpeg")
			live.store.put(storage.AttemptOutputKey(id, 0), primary)
			body := completeBody(t, "jpg", "image/jpeg", primary)
			if mode != "old worker" {
				var msg map[string]any
				if err := json.Unmarshal(body, &msg); err != nil {
					t.Fatal(err)
				}
				var receipts []spec.Receipt
				for i, edge := range []int{128, 256, 512} {
					payload := previewPNG(t, edge, edge)
					if i == 1 || mode == "malformed" {
						payload = []byte("invalid")
					}
					live.store.put(storage.AttemptOutputKey(id, i+1), payload)
					hash := sha256.Sum256(payload)
					receipts = append(receipts, spec.Receipt{Ordinal: i + 1, SHA256: hex.EncodeToString(hash[:]), ByteSize: len(payload)})
				}
				msg["extensions"] = map[string]any{"previews": receipts}
				body = mustJSON(t, msg)
			}
			for i := 0; i < 2; i++ {
				status, _, resp := postAttempt(t, live, attemptPaths(live.addr, id)[3], token, body)
				if status != 200 {
					t.Fatalf("complete %d: %s", status, resp)
				}
			}
			if jobStatusOf(t, live.pool, job) != "done" {
				t.Fatal("preview affected primary")
			}
			var roles []string
			if err := live.pool.QueryRow(t.Context(), "SELECT array_agg(role ORDER BY ordinal) FROM job_outputs WHERE job_id=$1", job).Scan(&roles); err != nil {
				t.Fatal(err)
			}
			if mode == "partial" {
				if len(roles) != 3 || roles[0] != "primary" || roles[1] != "thumbnail" || roles[2] != "preview" {
					t.Fatal(roles)
				}
			} else if len(roles) != 1 || roles[0] != "primary" {
				t.Fatal(roles)
			}
		})
	}
}
