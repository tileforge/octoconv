//go:build integration

package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"testing"
)

type composeService struct {
	NetworkMode string `json:"network_mode"`
	Networks    map[string]any
	Entrypoint  []string
	Build       struct{ Context string }
	Profiles    []string
	Volumes     []struct {
		Source, Target string
		ReadOnly       bool `json:"read_only"`
	}
	Ports []struct {
		HostIP string `json:"host_ip"`
	}
}

func TestComposeTopology(t *testing.T) {
	command := exec.Command("docker", "compose", "--profile", "*", "config", "--format", "json")
	command.Dir = "../../deploy/standalone"
	out, err := command.Output()
	if err != nil {
		t.Fatal(err)
	}
	var cfg struct{ Services map[string]composeService }
	if err := json.Unmarshal(out, &cfg); err != nil {
		t.Fatal(err)
	}
	for _, w := range catalog {
		s := cfg.Services[w.role]
		pin := regexp.MustCompile("^https://github[.]com/tileforge/octoconv-worker-" + w.family + "[.]git#[0-9a-f]{40}$")
		if !pin.MatchString(s.Build.Context) {
			t.Errorf("%s: unpinned build context %q", w.role, s.Build.Context)
		}
		if w.role != "archive" && !slices.Equal(s.Profiles, []string{w.family}) {
			t.Errorf("%s: invalid profile %v", w.role, s.Profiles)
		}
		if len(s.Entrypoint) < 5 || s.Entrypoint[2] != "worker" || s.Entrypoint[3] != strings.ToUpper(w.family) {
			t.Errorf("%s: launcher %v", w.role, s.Entrypoint)
		}
		if _, ok := s.Networks["workers"]; !ok || len(s.Networks) != 1 {
			t.Errorf("%s: network grants %v", w.role, s.Networks)
		}
		if len(s.Volumes) != 1 || s.Volumes[0].Source != "tls-"+w.role || s.Volumes[0].Target != "/identity" || !s.Volumes[0].ReadOnly {
			t.Errorf("%s: unexpected secret grants", w.role)
		}
	}
	for name, s := range cfg.Services {
		issuer := name == "bootstrap" || name == "renew"
		if issuer && s.NetworkMode != "none" {
			t.Errorf("%s has network access", name)
		}
		for _, vol := range s.Volumes {
			if !issuer && vol.Source == "authority" {
				t.Errorf("%s can read CA private key", name)
			}
			if name == "renew" && (strings.HasSuffix(vol.Source, "-secret") || (vol.Source == "authority" && !vol.ReadOnly)) {
				t.Errorf("renewal access to %s", vol.Source)
			}
		}
		for _, p := range s.Ports {
			if (name != "core" && name != "storage") || p.HostIP != "127.0.0.1" {
				t.Errorf("%s: unexpected port binding", name)
			}
		}
	}
}

func TestDistributedTopology(t *testing.T) {
	cmd := exec.Command("docker", "compose", "-f", "compose.yaml", "-f", "remote.yaml", "config", "--format", "json")
	cmd.Dir = "../../deploy/standalone"
	cmd.Env = append(os.Environ(), "WORKER_BIND=10.0.0.42", "WORKER_PUBLIC_HOST="+testHost, "REMOTE_WORKERS=cad-render", "FILES_PORT=19100", "COMPOSE_PROFILES=")
	out, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	var cfg struct {
		Services map[string]struct {
			composeService
			Environment map[string]string
		}
	}
	if err = json.Unmarshal(out, &cfg); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"bootstrap", "renew"} {
		if cfg.Services[name].NetworkMode != "none" {
			t.Fatalf("issuer %s is online", name)
		}
	}
	for _, name := range []string{"configure", "core"} {
		if cfg.Services[name].Environment["S3_ENDPOINT"] != testHost+":19100" {
			t.Fatalf("unreachable S3 links from %s", name)
		}
	}
	if _, ok := cfg.Services["cad-render"]; ok {
		t.Fatal("remote-only enrollment pulled in local CAD worker")
	}
	gw := cfg.Services["enroll"]
	if len(gw.Volumes) != 2 || len(gw.Ports) != 1 || gw.Ports[0].HostIP != "10.0.0.42" {
		t.Fatal("unexpected enrollment exposure")
	}
	for _, v := range gw.Volumes {
		if !v.ReadOnly || (v.Source != "tls-enroll" && v.Source != "issuer-socket") {
			t.Errorf("unsafe enrollment volume %s", v.Source)
		}
	}
	if cfg.Services["core"].Environment["WORKER_RENEW_SOCKET"] != renewalSocket {
		t.Fatal("missing renewal socket configuration")
	}
	sockets := map[string]bool{}
	for name, svc := range cfg.Services {
		for _, v := range svc.Volumes {
			if v.Source == "renewal-socket" {
				if v.Target != "/join/renew" || (name != "renew" && name != "core") || (name == "core") != v.ReadOnly {
					t.Fatalf("unsafe renewal mount on %s", name)
				}
				sockets[name] = true
			}
			if v.Source == "invitations" && name != "renew" {
				t.Errorf("role %s reads invitations", name)
			}
			if v.Source == "authority" && name != "renew" && name != "bootstrap" {
				t.Errorf("role %s has CA access", name)
			}
		}
	}
	if !sockets["core"] || !sockets["renew"] {
		t.Fatal("missing renewal socket mount")
	}
}
