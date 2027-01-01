//go:build integration

package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"testing"
)

func TestSearchTopology(t *testing.T) {
	for _, enabled := range []bool{false, true} {
		args := []string{"compose", "--env-file", "/dev/null", "-f", "compose.yaml"}
		if enabled {
			args = append(args, "-f", "search.yaml")
		}
		cmd := exec.Command("docker", append(args, "config", "--format", "json")...)
		cmd.Dir = "../../deploy/standalone"
		cmd.Env = append(os.Environ(), "COMPOSE_PROFILES=ui,cad-fingerprint")
		body, err := cmd.Output()
		if err != nil {
			t.Fatal(err)
		}
		var cfg struct {
			Services map[string]composeService
			Networks map[string]struct{ Internal bool }
		}
		if err := json.Unmarshal(body, &cfg); err != nil {
			t.Fatal(err)
		}
		services := cfg.Services
		core := services["core"].Environment
		search, hasSearch := services["search"]
		db, hasDB := services["search-db"]
		if services["postgres"].Image != "postgres:18" || hasSearch != enabled || hasDB != enabled {
			t.Fatal("Core must use PostgreSQL 18 and Search must be opt-in")
		}
		if !enabled {
			if core["SEARCH_ENABLED"] != "" || core["SEARCH_TOKEN_FILE"] != "" {
				t.Fatal("unexpected Search settings without overlay")
			}
			continue
		}
		if !regexp.MustCompile(`^https://github[.]com/tileforge/octoconv-search[.]git#[a-f0-9]{40}$`).MatchString(search.Build.Context) ||
			!regexp.MustCompile(`^pgvector/pgvector:pg18@sha256:[a-f0-9]{64}$`).MatchString(db.Image) {
			t.Fatal("missing Search or storage pin")
		}
		if _, shared := cfg.Networks["search-api"]; shared || len(search.Ports)+len(db.Ports) != 0 || len(search.Networks) != 1 || len(db.Networks) != 1 {
			t.Fatal("unexpected Search network exposure")
		}
		const socket = "/run/search-api/search.sock"
		if core["SEARCH_ENABLED"] != "true" || core["SEARCH_URL"] != "unix://"+socket || search.Environment["SEARCH_SOCKET"] != socket ||
			services["bootstrap"].Environment["PROVISION_SEARCH"] != "true" ||
			core["SEARCH_TOKEN_FILE"] != "/run/search/token" || search.Environment["SEARCH_TOKEN_FILE"] != core["SEARCH_TOKEN_FILE"] ||
			db.Environment["POSTGRES_PASSWORD_FILE"] != "/run/database/password" ||
			search.Environment["DB_PASSWORD_FILE"] != db.Environment["POSTGRES_PASSWORD_FILE"] {
			t.Fatal("expected private Search service and file credentials")
		}
		socketMounts := map[string]string{"bootstrap": "/provision/search-api", "core": "/run/search-api", "search": "/run/search-api"}
		for name, svc := range services {
			_, connected := svc.Networks["search-store"]
			if !cfg.Networks["search-store"].Internal || connected != (name == "search-db" || name == "search") {
				t.Errorf("unexpected network access for %s on search-store", name)
			}
			for _, v := range svc.Volumes {
				if v.Source == "search-api" {
					if target, ok := socketMounts[name]; !ok || target != v.Target || v.ReadOnly != (name == "core") {
						t.Errorf("unsafe socket mount for %s: %+v", name, v)
					}
					delete(socketMounts, name)
					continue
				}
				if name == "bootstrap" || !strings.HasPrefix(v.Source, "search-") {
					continue
				}
				if v.Source == "search-pgdata" && name == "search-db" {
					continue
				}
				if !v.ReadOnly || (v.Source == "search-token" && name != "core" && name != "search") ||
					(v.Source == "search-db-secret" && name != "search-db" && name != "search") {
					t.Errorf("%s has unsafe access to %s", name, v.Source)
				}
			}
		}
		if len(socketMounts) != 0 {
			t.Fatalf("missing socket mounts: %v", socketMounts)
		}
	}
}
