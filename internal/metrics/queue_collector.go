package metrics

import (
	"maps"
	"sync"

	"github.com/hibiken/asynq"
	"github.com/prometheus/client_golang/prometheus"
)

var queueDepthDesc = prometheus.NewDesc(
	"octoconv_queue_depth",
	"Number of tasks per queue and state across Asynq and Worker Protocol.",
	[]string{"queue", "state"},
	nil,
)

type queueInspector interface {
	GetQueueInfo(queue string) (*asynq.QueueInfo, error)
}

// Backlog contains protocol counts for one engine queue.
type Backlog struct {
	Pending int
	Active  int
	Retry   int
}

// QueueDepthCollector reports queue depth at scrape time.
type QueueDepthCollector struct {
	inspector queueInspector
	queues    []string

	mu      sync.Mutex
	backlog func() (map[string]Backlog, error)
}

// NewQueueDepthCollector returns a collector for the given queues.
func NewQueueDepthCollector(inspector *asynq.Inspector, queues ...string) *QueueDepthCollector {
	var src queueInspector
	if inspector != nil {
		src = inspector
	}
	return &QueueDepthCollector{inspector: src, queues: queues}
}

// SetProtocolBacklog adds protocol counts even when no Asynq queue exists.
// The callback includes idle engines so a completed job can bring the gauge back to zero.
func (c *QueueDepthCollector) SetProtocolBacklog(fn func() (map[string]Backlog, error)) {
	c.mu.Lock()
	c.backlog = fn
	c.mu.Unlock()
}

func (c *QueueDepthCollector) Describe(ch chan<- *prometheus.Desc) {
	ch <- queueDepthDesc
}

func (c *QueueDepthCollector) Collect(ch chan<- prometheus.Metric) {
	c.mu.Lock()
	read := c.backlog
	c.mu.Unlock()
	var protocol map[string]Backlog
	if read != nil {
		counts, err := read()
		if err == nil {
			protocol = maps.Clone(counts)
		}
	}
	for _, q := range c.queues {
		info, err := c.inspector.GetQueueInfo(q)
		if err != nil {
			continue
		}
		extra := protocol[q]
		delete(protocol, q)
		emitDepth(ch, q, "pending", info.Pending+extra.Pending)
		emitDepth(ch, q, "active", info.Active+extra.Active)
		emitDepth(ch, q, "retry", info.Retry+extra.Retry)
		emitDepth(ch, q, "scheduled", info.Scheduled)
		emitDepth(ch, q, "archived", info.Archived)
	}
	for q, counts := range protocol {
		emitDepth(ch, q, "pending", counts.Pending)
		emitDepth(ch, q, "active", counts.Active)
		emitDepth(ch, q, "retry", counts.Retry)
	}
}

func emitDepth(ch chan<- prometheus.Metric, queue, state string, value int) {
	ch <- prometheus.MustNewConstMetric(queueDepthDesc, prometheus.GaugeValue, float64(value), queue, state)
}
