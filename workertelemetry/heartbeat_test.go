package workertelemetry

import (
	"encoding/json"
	"os"
	"testing"
	"time"
)

func TestOptionalHeartbeat(t *testing.T) {
	t.Setenv("OCTOCONV_WORKER_METRICS", "")
	if got := string(New().Heartbeat()); got != bare {
		t.Fatalf("unexpected legacy body %s", got)
	}
	t.Setenv("OCTOCONV_WORKER_METRICS", "1")
	t.Setenv("OCTOCONV_WORKER_VERSION", "build-abcd")
	s := New()
	s.read = func(string) ([]byte, error) { return nil, os.ErrNotExist }
	var msg struct {
		Version    int                       `json:"protocol_version"`
		Extensions map[string]resourceSample `json:"extensions"`
	}
	if err := json.Unmarshal(s.Heartbeat(), &msg); err != nil {
		t.Fatal(err)
	}
	m := msg.Extensions["resources"]
	if msg.Version != 2 || m.Version != "build-abcd" || m.UptimeSeconds < 0 || m.MemoryBytes != nil || m.CPUPercent != nil {
		t.Fatalf("missing cgroup: %+v", msg)
	}
}

func TestHostHierarchyIsNotSampled(t *testing.T) {
	for _, kind := range []string{"", "threaded", "domain (invalid)"} {
		s := Sampler{read: func(path string) ([]byte, error) {
			switch path {
			case "/proc/self/cgroup":
				return []byte("0::/\n"), nil
			case "/sys/fs/cgroup/cgroup.type":
				if kind == "" {
					return nil, os.ErrNotExist
				}
				return []byte(kind), nil
			default:
				t.Fatalf("read a host counter at %s", path)
				return nil, os.ErrPermission
			}
		}}
		if m := s.sample(time.Now()); m.CPUPercent != nil || m.MemoryBytes != nil {
			t.Fatal("sent host counters")
		}
	}
}

func TestCgroupDelta(t *testing.T) {
	files := map[string]string{
		"/sys/fs/cgroup/cgroup.type":    "domain\n",
		"/proc/self/cgroup":             "0::/\n",
		"/sys/fs/cgroup/memory.current": "1048576\n",
		"/sys/fs/cgroup/cpu.stat":       "user_usec 10\nusage_usec 6000\n",
	}
	s := Sampler{read: func(path string) ([]byte, error) { return []byte(files[path]), nil }}
	first := s.sample(processStart)
	if first.CPUPercent != nil || first.MemoryBytes == nil || *first.MemoryBytes != 1048576 {
		t.Fatal(first)
	}
	files["/sys/fs/cgroup/cpu.stat"] = "usage_usec 3006000"
	next := s.sample(processStart.Add(2 * time.Second))
	if next.CPUPercent == nil || *next.CPUPercent != 150 || next.UptimeSeconds != 2 {
		t.Fatal(next)
	}
	files["/sys/fs/cgroup/cpu.stat"] = "usage_usec 1"
	files["/sys/fs/cgroup/memory.current"] = "max"
	if bad := s.sample(processStart.Add(3 * time.Second)); bad.CPUPercent != nil || bad.MemoryBytes != nil {
		t.Fatal(bad)
	}
	files["/proc/self/cgroup"] = "0::/system.slice/worker"
	files["/sys/fs/cgroup/memory.current"] = "50"
	if shared := s.sample(processStart.Add(4 * time.Second)); shared.MemoryBytes != nil || shared.CPUPercent != nil {
		t.Fatal(shared)
	}
}
