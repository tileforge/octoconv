//go:build integration

package api

import (
	"net/url"
	"sort"
	"testing"

	"github.com/google/uuid"
)

func TestClientActiveJobsAccess(t *testing.T) {
	a := setupClientAdmin(t)
	c := a.issue(t, clientPath, "Factory")
	path := clientPath + "/" + c.Client.String() + "/active-jobs"
	const flag = "X-Octoconv-Client-Jobs"
	if a.call(t, a.token, "GET", "/v1/formats", "", 200).Header().Get(flag) != "v1" || a.call(t, c.Secret, "GET", "/v1/formats", "", 200).Header().Get(flag) != "" {
		t.Fatal("wrong capability")
	}
	a.call(t, "", "GET", path, "", 401)
	a.call(t, c.Secret, "GET", path, "", 404)
	a.call(t, a.token, "GET", clientPath+"/invalid/active-jobs", "", 404)
	a.call(t, a.token, "GET", clientPath+"/"+uuid.NewString()+"/active-jobs", "", 404)
	a.call(t, a.token, "GET", path+"?cursor=bad", "", 400)
	for _, query := range []string{"status=done", "status=awaiting_upload", "status=active&status=queued", "engine=bad", "limit=-1", "limit=0", "limit=101", "limit=1.5", "client_id=" + a.operator.String()} {
		t.Run(query, func(t *testing.T) { a.call(t, a.token, "GET", path+"?"+query, "", 422) })
	}
}

func TestClientActiveJobsCursor(t *testing.T) {
	a := setupClientAdmin(t)
	c := a.issue(t, clientPath, "Factory")
	other := a.issue(t, clientPath, "Other")
	path := clientPath + "/" + c.Client.String() + "/active-jobs"
	var ids []uuid.UUID
	for range 4 {
		ids = append(ids, a.addWork(t, c.Client, "image"))
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i].String() < ids[j].String() })
	pool := workerAdminPool(t)
	if _, err := pool.Exec(t.Context(), `UPDATE jobs SET created_at=now()-interval '2 hours' WHERE client_id=$1`, c.Client); err != nil {
		t.Fatal(err)
	}
	if err := a.repo.SetEnabled(t.Context(), c.Client, false); err != nil {
		t.Fatal(err)
	}
	first := a.workPage(t, path+"?limit=2")
	if len(first.Jobs) != 2 || first.NextCursor == nil || first.Jobs[0].ID != ids[0] || first.Jobs[1].ID != ids[1] {
		t.Fatal("incorrect first page")
	}
	cursor := url.QueryEscape(*first.NextCursor)
	for _, prefix := range []string{path + "?engine=image&", path + "?status=queued&", clientPath + "/" + other.Client.String() + "/active-jobs?"} {
		a.call(t, a.token, "GET", prefix+"cursor="+cursor, "", 400)
	}
	if err := a.jobs.Cancel(t.Context(), ids[1]); err != nil {
		t.Fatal(err)
	}
	last := a.workPage(t, path+"?limit=2&cursor="+cursor)
	if len(last.Jobs) != 2 || last.NextCursor != nil || last.Jobs[0].ID != ids[2] || last.Jobs[1].ID != ids[3] || last.Engines[0].Queued != 3 {
		t.Fatal("pagination drifted after cancellation")
	}
}
