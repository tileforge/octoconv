//go:build integration

package api

import (
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/tileforge/octoconv/internal/clients"
	"github.com/tileforge/octoconv/internal/convert"
)

func TestClientLimitsGuard(t *testing.T) {
	a := setupClientAdmin(t)
	c := a.issue(t, clientPath, "Factory")
	path := clientPath + "/" + c.Client.String() + "/limits"
	view := a.limits(t, path)
	raw := limitsBody(t, view)
	const flag = "X-Octoconv-Client-Limits"
	if a.call(t, a.token, "GET", "/v1/formats", "", 200).Header().Get(flag) != "v1" || a.call(t, c.Secret, "GET", "/v1/formats", "", 200).Header().Get(flag) != "" {
		t.Fatal("wrong capability")
	}
	for _, method := range []string{"GET", "PUT"} {
		a.call(t, "", method, path, raw, 401)
		a.call(t, c.Secret, method, path, raw, 404)
		a.call(t, a.token, method, clientPath+"/"+uuid.NewString()+"/limits", raw, 404)
	}
	a.call(t, a.token, "PUT", clientPath+"/"+a.operator.String()+"/limits", raw, 409)
	for _, tc := range []struct {
		name, old, next string
		status          int
	}{
		{"missing", `"max_daily_jobs":null,`, "", 400},
		{"duplicate", `"max_concurrent":null`, `"max_concurrent":1,"max_concurrent":null`, 400},
		{"unknown", `"max_daily_jobs"`, `"jobs"`, 400},
		{"negative", `"max_concurrent":null`, `"max_concurrent":-1`, 422},
		{"concurrent overflow", `"max_concurrent":null`, `"max_concurrent":2147483648`, 422},
		{"numeric", `"max_daily_jobs":null`, `"max_daily_jobs":1`, 400},
		{"negative bytes", `"max_daily_bytes":null`, `"max_daily_bytes":"-1"`, 422},
		{"overflow", `"max_daily_bytes":null`, `"max_daily_bytes":"9223372036854775808"`, 422},
		{"mode", `"observe"`, `"off"`, 422},
		{"revision", view.Revision, "", 422},
		{"unknown engine", view.Limits[0].Engine, "unknown", 422},
		{"repeated engine", view.Limits[0].Engine, view.Limits[1].Engine, 422},
		{"oversized", `"observe"`, `"observe"` + strings.Repeat(" ", smallBodyMaxBytes), 400},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := strings.Replace(raw, tc.old, tc.next, 1)
			if raw == body {
				t.Fatal("fixture did not match")
			}
			a.call(t, a.token, "PUT", path, body, tc.status)
		})
	}
	view.Limits = view.Limits[1:]
	a.call(t, a.token, "PUT", path, limitsBody(t, view), 422)
	if a.limits(t, path).Revision != view.Revision {
		t.Fatal("invalid request changed settings")
	}
	protected, err := a.repo.Create(t.Context(), "dedicated", uuid.NewString())
	if err != nil {
		t.Fatal(err)
	}
	if err := a.repo.ProtectOperators(t.Context(), map[uuid.UUID]struct{}{protected: {}}); err != nil {
		t.Fatal(err)
	}
	target := clientPath + "/" + protected.String() + "/limits"
	a.call(t, a.token, "PUT", target, limitsBody(t, a.limits(t, target)), 409)
}

func TestClientLimitsConflicts(t *testing.T) {
	a := setupClientAdmin(t)
	c := a.issue(t, clientPath, "Production")
	path := clientPath + "/" + c.Client.String() + "/limits"
	view := a.limits(t, path)
	view.Mode = "enforce"
	value := int64(100)
	if err := a.repo.SetLimit(t.Context(), c.Client, clients.Limit{Engine: convert.EngineCAD, MaxDailyJobs: &value}); err != nil {
		t.Fatal(err)
	}
	a.call(t, a.token, "PUT", path, limitsBody(t, view), 409)
	current := a.limits(t, path)
	if current.Mode != "observe" {
		t.Fatal("stale edit changed mode")
	}
	if err := a.repo.SetEnforcementMode(t.Context(), c.Client, "enforce"); err != nil {
		t.Fatal(err)
	}
	a.call(t, a.token, "PUT", path, limitsBody(t, current), 409)
	if a.limits(t, path).Mode != "enforce" {
		t.Fatal("lost mode change")
	}
}
