//go:build integration

package api

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/tileforge/octoconv/internal/jobs"
)

func TestClientUsageAccess(t *testing.T) {
	a := setupClientAdmin(t)
	c := a.issue(t, clientPath, "Factory")
	path := clientPath + "/" + c.Client.String() + "/usage"
	const flag = "X-Octoconv-Client-Usage"
	if a.call(t, a.token, "GET", "/v1/formats", "", 200).Header().Get(flag) != "v1" || a.call(t, c.Secret, "GET", "/v1/formats", "", 200).Header().Get(flag) != "" {
		t.Fatal("wrong capability")
	}
	a.call(t, "", "GET", path, "", 401)
	a.call(t, c.Secret, "GET", path, "", 404)
	a.call(t, a.token, "GET", clientPath+"/invalid/usage", "", 404)
	a.call(t, a.token, "GET", clientPath+"/"+uuid.NewString()+"/usage", "", 404)
	a.call(t, a.token, "GET", path+"?period=10d", "", 422)
	a.call(t, a.token, "GET", path+"?period=7d&period=today", "", 422)
	data := a.call(t, a.token, "GET", path, "", 200)
	if !strings.Contains(data.Body.String(), `"daily":[]`) || !strings.Contains(data.Body.String(), `"live":[]`) {
		t.Fatal("missing empty arrays")
	}
}

func TestClientUsageWindows(t *testing.T) {
	a := setupClientAdmin(t)
	c := a.issue(t, clientPath, "Factory")
	other := a.issue(t, clientPath, "Another")
	path := clientPath + "/" + c.Client.String() + "/usage"
	pool := workerAdminPool(t)
	ctx := t.Context()
	_, err := pool.Exec(ctx, `INSERT INTO client_usage_daily(client_id,engine,day,status,job_count,bytes_in,bytes_out,wall_seconds)
 SELECT account,engine,(now() AT TIME ZONE 'utc')::date - age,status,n,b,n,1.5 FROM (VALUES
 ($1::uuid,'cad',0,'done',2,9007199254740993::bigint),
 ($1,'cad',0,'failed',1,5),($1,'cad',0,'canceled',3,6),($1,'image',6,'done',1,7),
 ($1,'image',7,'failed',1,8),($1,'image',29,'done',1,9),($1,'cad',30,'failed',1,99),
 ($2::uuid,'av',0,'done',99,999)) AS v(account,engine,age,status,n,b)`, c.Client, other.Client)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		period        string
		days, entries int
	}{{"today", 1, 1}, {"7d", 7, 2}, {"30d", 30, 4}} {
		t.Run(tc.period, func(t *testing.T) {
			rec := a.call(t, a.token, "GET", path+"?period="+tc.period, "", 200)
			var report struct {
				jobs.ClientUsage
				Period string `json:"period"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &report); err != nil {
				t.Fatal(err)
			}
			if report.ClientID != c.Client || report.Period != tc.period || len(report.Daily) != tc.entries {
				t.Fatalf("wrong scope or window: %+v", report)
			}
			day, err := time.Parse(time.DateOnly, report.DayTo)
			if err != nil || day.AddDate(0, 0, 1-tc.days).Format(time.DateOnly) != report.DayFrom || report.SnapshotAt.UTC().Format(time.DateOnly) != report.DayTo {
				t.Fatal("incorrect UTC range")
			}
			row := report.Daily[len(report.Daily)-1]
			if row.Engine != "cad" || row.Day != report.DayTo || row.Done != 2 || row.Failed != 1 || row.Canceled != 3 || row.BytesIn != "9007199254741004" || row.BytesOut != "6" || row.WallSeconds != 4.5 {
				t.Fatalf("bad rollup: %+v", row)
			}
			if strings.Contains(rec.Body.String(), other.Client.String()) {
				t.Fatal("foreign report")
			}
		})
	}
}
