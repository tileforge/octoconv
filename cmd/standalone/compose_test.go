//go:build integration

package main

import (
	"encoding/json"
	"maps"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"testing"
)

type composeService struct {
	Image       string
	Cgroup      string
	Environment map[string]string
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
		HostIP    string `json:"host_ip"`
		Target    int
		Published string
	}
}

func TestComposeTopology(t *testing.T) {
	command := exec.Command("docker", "compose", "--profile", "*", "config", "--format", "json")
	command.Dir = "../../deploy/standalone"
	command.Env = append(os.Environ(), "OCTOCONV_WORKER_METRICS=")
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
		} else if _, revision, _ := strings.Cut(s.Build.Context, "#"); s.Environment["OCTOCONV_WORKER_VERSION"] != "git-"+revision[:12] {
			t.Errorf("%s: worker version does not match the pinned build", w.role)
		}
		if s.Cgroup != "private" || s.Environment["OCTOCONV_WORKER_METRICS"] != "1" {
			t.Errorf("%s: expected container metrics in a private cgroup namespace", w.role)
		}
		if w.role != "archive" && !slices.Equal(s.Profiles, []string{w.profile()}) {
			t.Errorf("%s: invalid profile %v", w.role, s.Profiles)
		}
		if len(s.Entrypoint) < 5 || s.Entrypoint[2] != "worker" || s.Entrypoint[3] != strings.ToUpper(w.family) {
			t.Errorf("%s: launcher %v", w.role, s.Entrypoint)
		}
		if _, ok := s.Networks["workers"]; !ok || len(s.Networks) != 1 {
			t.Errorf("%s: network grants %v", w.role, s.Networks)
		}
		required := map[string]string{"/identity": "tls-" + w.role}
		if w.role == "antivirus" {
			required["/scan"] = "antivirus-socket"
		}
		for _, mount := range s.Volumes {
			expected, ok := required[mount.Target]
			if !ok || mount.Source != expected || !mount.ReadOnly {
				t.Errorf("%s: unexpected mount %+v", w.role, mount)
			}
			delete(required, mount.Target)
		}
		if len(required) != 0 {
			t.Errorf("%s: missing mounts %v", w.role, required)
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
			if (name != "core" && name != "storage" && name != "ui") || p.HostIP != "127.0.0.1" {
				t.Errorf("%s: unexpected port binding", name)
			}
		}
	}
}

func TestDisableWorkerMetrics(t *testing.T) {
	cmd := exec.Command("docker", "compose", "--profile", "*", "config", "--format", "json")
	cmd.Dir = "../../deploy/standalone"
	cmd.Env = append(os.Environ(), "OCTOCONV_WORKER_METRICS=0")
	out, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	var cfg struct{ Services map[string]composeService }
	if err := json.Unmarshal(out, &cfg); err != nil {
		t.Fatal(err)
	}
	for _, w := range catalog {
		if cfg.Services[w.role].Environment["OCTOCONV_WORKER_METRICS"] != "0" {
			t.Errorf("%s: worker metrics opt-out ignored", w.role)
		}
	}
}

func TestUIProfile(t *testing.T) {
	const operator = "a40118ba-6261-4f97-a65c-25cf38de8ac6"
	for _, tc := range []struct{ profiles, port, image string }{
		{"", "", ""},
		{"ui", "", ""},
		{"ui,av-optimize", "", ""},
		{"ui,document,imagepdf", "", ""},
		{"ui,image-render,html-render,ocr,ocr-render", "", ""},
		{"ui,image,cad,audio", "18080", "octoconv-ui:local"},
	} {
		t.Run("profiles="+tc.profiles, func(t *testing.T) {
			cmd := exec.Command("docker", "compose", "-f", "compose.yaml", "config", "--format", "json")
			cmd.Dir = "../../deploy/standalone"
			cmd.Env = append(os.Environ(), "COMPOSE_PROFILES="+tc.profiles, "UI_PORT="+tc.port, "FILES_PORT=19222", "OCTOCONV_UI_IMAGE="+tc.image, "OPERATOR_CLIENT_IDS="+operator)
			out, err := cmd.Output()
			if err != nil {
				t.Fatal(err)
			}
			var cfg struct{ Services map[string]composeService }
			if err = json.Unmarshal(out, &cfg); err != nil {
				t.Fatal(err)
			}
			if cfg.Services["core"].Environment["OPERATOR_CLIENT_IDS"] != operator {
				t.Fatal("operator access missing from Core")
			}
			s, ok := cfg.Services["ui"]
			if tc.profiles == "" {
				if ok {
					t.Fatal("UI must be opt-in")
				}
				return
			}
			if !ok || !slices.Equal(s.Profiles, []string{"ui"}) {
				t.Fatal("missing UI profile")
			}
			port := tc.port
			if port == "" {
				port = "8080"
			}
			if len(s.Ports) != 1 || s.Ports[0].HostIP != "127.0.0.1" || s.Ports[0].Target != 8080 || s.Ports[0].Published != port {
				t.Fatalf("unexpected UI binding %v", s.Ports)
			}
			if tc.image == "" {
				if !regexp.MustCompile(`^ghcr[.]io/tileforge/octoconv-ui:v[0-9]+[.][0-9]+[.][0-9]+@sha256:[a-f0-9]{64}$`).MatchString(s.Image) {
					t.Fatalf("unversioned UI image %q", s.Image)
				}
			} else if s.Image != tc.image {
				t.Fatalf("UI image override ignored: %q", s.Image)
			}
			checkUIAccess(t, s, "", "19222")
			profiles := strings.Split(tc.profiles, ",")
			for _, w := range catalog {
				_, started := cfg.Services[w.role]
				want := w.family == "archive" || slices.Contains(profiles, w.profile())
				if started != want {
					t.Errorf("unexpected selection for worker %s", w.role)
				}
			}
		})
	}
}

func checkUIAccess(t *testing.T, s composeService, host, port string) {
	t.Helper()
	if _, ok := s.Networks["public"]; !ok || len(s.Networks) != 1 ||
		len(s.Volumes) != 1 || s.Volumes[0].Source != "ui-ca" || !s.Volumes[0].ReadOnly || s.Volumes[0].Target != "/etc/octoconv/trust" {
		t.Fatal("UI must use the public network without secret mounts")
	}
	want := map[string]string{"OCTOCONV_API_UPSTREAM": "http://core:8090", "OCTOCONV_FILES_PORT": port}
	if host != "" {
		want["OCTOCONV_FILES_HOST"] = host
	}
	if !maps.Equal(s.Environment, want) {
		t.Fatal("unexpected UI configuration")
	}
}

func TestDistributedTopology(t *testing.T) {
	cmd := exec.Command("docker", "compose", "-f", "compose.yaml", "-f", "remote.yaml", "config", "--format", "json")
	cmd.Dir = "../../deploy/standalone"
	cmd.Env = append(os.Environ(), "WORKER_BIND=10.0.0.42", "WORKER_PUBLIC_HOST="+testHost, "REMOTE_WORKERS=cad-render", "FILES_PORT=19100", "COMPOSE_PROFILES=ui")
	out, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	var cfg struct {
		Services map[string]composeService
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
	checkUIAccess(t, cfg.Services["ui"], testHost, "19100")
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
