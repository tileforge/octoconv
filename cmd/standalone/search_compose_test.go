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
		if len(search.Ports)+len(db.Ports) != 0 || len(search.Networks) != 2 || len(db.Networks) != 1 {
			t.Fatal("unexpected Search network exposure")
		}
		if core["SEARCH_ENABLED"] != "true" || core["SEARCH_URL"] != "http://search:8080" ||
			core["SEARCH_TOKEN_FILE"] != "/run/search/token" || search.Environment["SEARCH_TOKEN_FILE"] != core["SEARCH_TOKEN_FILE"] ||
			db.Environment["POSTGRES_PASSWORD_FILE"] != "/run/database/password" ||
			search.Environment["DB_PASSWORD_FILE"] != db.Environment["POSTGRES_PASSWORD_FILE"] {
			t.Fatal("expected private Search service and file credentials")
		}
		for name, svc := range services {
			for network, peer := range map[string]string{"search-api": "core", "search-store": "search-db"} {
				_, connected := svc.Networks[network]
				if !cfg.Networks[network].Internal || connected != (name == peer || name == "search") {
					t.Errorf("unexpected network access for %s on %s", name, network)
				}
			}
			for _, v := range svc.Volumes {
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
	}
}
