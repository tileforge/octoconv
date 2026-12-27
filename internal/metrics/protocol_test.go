package metrics

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
	dto "github.com/prometheus/client_model/go"
)

func TestProtocolOutcomeMetrics(t *testing.T) {
	id := uuid.New()
	const engine, status = "document", "done"
	all := jobOutcomes.WithLabelValues(engine, status)
	client := clientJobOutcomes.WithLabelValues(clientLabel(id.String()), engine, status)
	beforeAll, beforeClient := testutil.ToFloat64(all), testutil.ToFloat64(client)
	hist := jobDuration.WithLabelValues(engine, status).(prometheus.Histogram)
	read := func() *dto.Histogram {
		t.Helper()
		var m dto.Metric
		if err := hist.Write(&m); err != nil {
			t.Fatal(err)
		}
		return m.GetHistogram()
	}
	before := read()
	RecordProtocolOutcome(&id, engine, status, 1500*time.Millisecond)
	RecordProtocolOutcome(nil, engine, status, 500*time.Millisecond)
	after := read()
	if testutil.ToFloat64(all)-beforeAll != 2 || testutil.ToFloat64(client)-beforeClient != 1 {
		t.Fatal("expected both jobs in aggregate, only the identified one in the client counter")
	}
	if after.GetSampleCount()-before.GetSampleCount() != 2 || after.GetSampleSum()-before.GetSampleSum() != 2 {
		t.Fatalf("unexpected durations before %v after %v", before, after)
	}
}

func TestProtocolQueuesWithoutAsynq(t *testing.T) {
	depth := NewQueueDepthCollector(nil)
	depth.SetProtocolBacklog(func() (map[string]Backlog, error) {
		return map[string]Backlog{"image": {Pending: 2}, "cad": {Active: 1, Retry: 3}, "document": {}}, nil
	})
	got := collectGauges(t, depth)
	if len(got) != 9 || got["image/pending"] != 2 || got["cad/active"] != 1 || got["cad/retry"] != 3 {
		t.Fatalf("protocol-only depths %v", got)
	}
	if idle, ok := got["document/pending"]; !ok || idle != 0 {
		t.Fatal("missing idle queue")
	}
}
