package sim

import (
	"strings"
	"testing"
	"time"

	"github.com/ondrejsikax/metrics-generator/internal/knobs"
	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"
)

func setup(t *testing.T) (*knobs.State, *Sim, *prometheus.Registry) {
	t.Helper()
	st, err := knobs.New(knobs.DefaultSpecs(100*knobs.GiB), map[string]float64{knobs.RequestRate: 200}, []string{"/a", "/b"})
	if err != nil {
		t.Fatal(err)
	}
	s, err := New(st, Options{
		Methods:           map[string]float64{"GET": 1, "POST": 1},
		Buckets:           prometheus.DefBuckets,
		SeasonalityPeriod: time.Hour,
		DiskSize:          100 * knobs.GiB,
		Seed:              1,
	}, time.Unix(0, 0))
	if err != nil {
		t.Fatal(err)
	}
	reg := prometheus.NewRegistry()
	reg.MustRegister(s)
	return st, s, reg
}

func gather(t *testing.T, reg *prometheus.Registry) map[string]*dto.MetricFamily {
	t.Helper()
	mfs, err := reg.Gather()
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]*dto.MetricFamily{}
	for _, mf := range mfs {
		out[mf.GetName()] = mf
	}
	return out
}

func total(mf *dto.MetricFamily) float64 {
	sum := 0.0
	for _, m := range mf.GetMetric() {
		sum += m.GetCounter().GetValue()
	}
	return sum
}

func step(s *Sim, n int) {
	for i := range n {
		s.Step(time.Unix(int64(i+1), 0), 1)
	}
}

func f(v float64) *float64 { return &v }

func TestCountersAreMonotonic(t *testing.T) {
	_, s, reg := setup(t)
	prev := 0.0
	for i := range 20 {
		s.Step(time.Unix(int64(i+1), 0), 1)
		cur := total(gather(t, reg)["http_requests_total"])
		if cur < prev {
			t.Fatalf("tick %d: counter went down from %g to %g", i, prev, cur)
		}
		prev = cur
	}
	// About 200 req/s for 20s.
	if prev < 3000 || prev > 5000 {
		t.Fatalf("unexpected total %g", prev)
	}
}

func TestErrorRate(t *testing.T) {
	st, s, reg := setup(t)
	_ = st.Apply([]knobs.Change{{Key: knobs.Key{Name: knobs.ErrorRate}, Value: f(50)}, {Key: knobs.Key{Name: knobs.Noise}, Value: f(0)}}, 0)
	step(s, 20)
	errs, all := 0.0, 0.0
	for _, m := range gather(t, reg)["http_requests_total"].GetMetric() {
		for _, l := range m.GetLabel() {
			if l.GetName() == "status_code" && strings.HasPrefix(l.GetValue(), "5") {
				errs += m.GetCounter().GetValue()
			}
		}
		all += m.GetCounter().GetValue()
	}
	if r := errs / all; r < 0.45 || r > 0.55 {
		t.Fatalf("error ratio %g, want about 0.5", r)
	}
}

func TestRestart(t *testing.T) {
	st, s, reg := setup(t)
	_ = st.Apply([]knobs.Change{{Key: knobs.Key{Name: knobs.MemoryBytes}, Value: f(4 * knobs.GiB)}}, 0)
	step(s, 5)
	s.Restart()
	mfs := gather(t, reg)
	if _, ok := mfs["http_requests_total"]; ok {
		t.Fatal("counters must start from scratch after a restart")
	}
	if st.Value(knobs.MemoryBytes) != 256*knobs.MiB {
		t.Fatal("restart must free memory")
	}
	step(s, 1)
	if total(gather(t, reg)["http_requests_total"]) > 400 {
		t.Fatal("counter did not restart from 0")
	}
}

func TestRemovedPathDisappears(t *testing.T) {
	st, s, reg := setup(t)
	step(s, 2)
	_ = st.SetPaths([]string{"/a"})
	step(s, 1)
	for name, mf := range gather(t, reg) {
		for _, m := range mf.GetMetric() {
			for _, l := range m.GetLabel() {
				if l.GetName() == "path" && l.GetValue() == "/b" {
					t.Fatalf("%s still has path=/b", name)
				}
			}
		}
	}
}

func TestHighCardinality(t *testing.T) {
	st, s, reg := setup(t)
	_ = st.Apply([]knobs.Change{{Key: knobs.Key{Name: knobs.HighCardinality}, Value: f(1000)}}, 0)
	step(s, 5)
	mf := gather(t, reg)["http_requests_total"]
	if n := len(mf.GetMetric()); n < 500 {
		t.Fatalf("expected many series with user_id, got %d", n)
	}
	for _, m := range mf.GetMetric() {
		if len(m.GetLabel()) != 4 {
			t.Fatal("all series must have the user_id label while it is on")
		}
	}
	_ = st.Apply([]knobs.Change{{Key: knobs.Key{Name: knobs.HighCardinality}, Value: f(0)}}, 0)
	step(s, 1)
	for _, m := range gather(t, reg)["http_requests_total"].GetMetric() {
		if len(m.GetLabel()) != 3 {
			t.Fatal("user_id label must be gone when off")
		}
	}
}

func TestQueueGrowsWhenConsumersAreSlow(t *testing.T) {
	st, s, _ := setup(t)
	_ = st.Apply([]knobs.Change{{Key: knobs.Key{Name: knobs.QueueConsumerSpeed}, Value: f(0.5)}}, 0)
	step(s, 30)
	h := s.History(0)
	if h[len(h)-1].Queue < 100 {
		t.Fatalf("queue did not grow: %g", h[len(h)-1].Queue)
	}
}

func TestHistory(t *testing.T) {
	_, s, _ := setup(t)
	step(s, 3)
	h := s.History(0)
	if len(h) != 3 {
		t.Fatalf("got %d points", len(h))
	}
	if got := s.History(h[1].T); len(got) != 1 {
		t.Fatalf("since filter: got %d points", len(got))
	}
	if h[0].P99 == nil || *h[0].P99 < *h[0].P50 {
		t.Fatal("quantiles missing or out of order")
	}
}
