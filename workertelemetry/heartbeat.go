// Package workertelemetry adds optional container statistics to Worker Protocol v2.
package workertelemetry

import (
	"encoding/json"
	"os"
	"regexp"
	"runtime/debug"
	"strconv"
	"strings"
	"time"
)

const bare = `{"protocol_version":2}`

var (
	processStart = time.Now()
	validVersion = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._+-]{0,63}$`)
)

// Sampler belongs to a single heartbeat loop. It has no goroutine of its own.
type Sampler struct {
	enabled bool
	version string
	read    func(string) ([]byte, error)
	last    time.Time
	cpu     uint64
}

type resourceSample struct {
	UptimeSeconds int64    `json:"uptime_seconds"`
	Version       string   `json:"version,omitempty"`
	CPUPercent    *float64 `json:"cpu_percent,omitempty"`
	MemoryBytes   *uint64  `json:"memory_bytes,omitempty"`
}

func version() string {
	if v := os.Getenv("OCTOCONV_WORKER_VERSION"); validVersion.MatchString(v) {
		return v
	}
	if info, ok := debug.ReadBuildInfo(); ok {
		for _, s := range info.Settings {
			if s.Key == "vcs.revision" && validVersion.MatchString(s.Value) {
				return s.Value
			}
		}
		if validVersion.MatchString(info.Main.Version) {
			return info.Main.Version
		}
	}
	return ""
}

// New opts in only when the operator explicitly enables sampling. The worker
// must have its own cgroup namespace with the container mounted at its root.
func New() *Sampler {
	s := &Sampler{enabled: os.Getenv("OCTOCONV_WORKER_METRICS") == "1", read: os.ReadFile}
	if s.enabled {
		s.version = version()
		s.sample(time.Now())
	}
	return s
}

// Heartbeat always returns a valid request, even if a counter disappears.
func (s *Sampler) Heartbeat() []byte {
	if !s.enabled {
		return []byte(bare)
	}
	body, err := json.Marshal(struct {
		Version    int                       `json:"protocol_version"`
		Extensions map[string]resourceSample `json:"extensions"`
	}{2, map[string]resourceSample{"resources": s.sample(time.Now())}})
	if err != nil {
		return []byte(bare)
	}
	return body
}

func (s *Sampler) sample(now time.Time) resourceSample {
	out := resourceSample{UptimeSeconds: int64(now.Sub(processStart) / time.Second), Version: s.version}
	prev := s.last
	s.last = time.Time{}
	group, err := s.read("/proc/self/cgroup")
	if err != nil || strings.TrimSpace(string(group)) != "0::/" {
		return out
	}
	// 0::/ can also identify the host hierarchy root. Linux exposes
	// cgroup.type only for non-root groups. Fail closed on ambiguous mounts.
	kind, err := s.read("/sys/fs/cgroup/cgroup.type")
	if err != nil || strings.TrimSpace(string(kind)) != "domain" {
		return out
	}
	if raw, err := s.read("/sys/fs/cgroup/memory.current"); err == nil {
		if n, err := strconv.ParseUint(strings.TrimSpace(string(raw)), 10, 63); err == nil {
			out.MemoryBytes = &n
		}
	}
	raw, err := s.read("/sys/fs/cgroup/cpu.stat")
	if err != nil {
		return out
	}
	for _, line := range strings.Split(string(raw), "\n") {
		fields := strings.Fields(line)
		if len(fields) != 2 || fields[0] != "usage_usec" {
			continue
		}
		usage, err := strconv.ParseUint(fields[1], 10, 64)
		if err != nil {
			break
		}
		if elapsed := now.Sub(prev).Microseconds(); !prev.IsZero() && elapsed > 0 && usage >= s.cpu {
			value := 100 * float64(usage-s.cpu) / float64(elapsed)
			out.CPUPercent = &value
		}
		s.cpu, s.last = usage, now
		break
	}
	return out
}
