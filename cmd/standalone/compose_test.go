//go:build integration

package main

import (
	"encoding/json"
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
