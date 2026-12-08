package preset

import (
	"testing"
	"time"

	"github.com/ondrejsikax/metrics-generator/internal/knobs"
)

func setup(t *testing.T) (*knobs.State, *Manager, *time.Time) {
	t.Helper()
	st, err := knobs.New(knobs.DefaultSpecs(100*knobs.GiB), nil, []string{"/a", "/b"})
	if err != nil {
		t.Fatal(err)
	}
	m, err := NewManager(st, nil)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Unix(1000, 0)
	clock := func() time.Time { return now }
	st.SetClock(clock)
	m.SetClock(clock)
	return st, m, &now
}

func d(v time.Duration) *time.Duration { return &v }

func running(m *Manager, name string) bool {
	for _, i := range m.List() {
		if i.Name == name {
			return i.Status.Running
		}
	}
	return false
}

func TestTimedPresetExpires(t *testing.T) {
	st, m, now := setup(t)
	if err := m.Start("traffic-spike", d(time.Minute), map[string]any{"factor": 4.0}); err != nil {
		t.Fatal(err)
	}
	if got := st.Value(knobs.RequestRate); got != 200 {
		t.Fatalf("spike: got %g", got)
	}
	*now = now.Add(59 * time.Second)
	m.Tick()
	if !running(m, "traffic-spike") {
		t.Fatal("stopped too early")
	}
	*now = now.Add(time.Second)
	m.Tick()
	if running(m, "traffic-spike") {
		t.Fatal("not stopped after its duration")
	}
	if got := st.Value(knobs.RequestRate); got != 50 {
		t.Fatalf("not restored: got %g", got)
	}
}

func TestPresetOnOnePath(t *testing.T) {
	st, m, _ := setup(t)
	if err := m.Start("traffic-spike", nil, map[string]any{"factor": 10.0, "path": "/a"}); err != nil {
		t.Fatal(err)
	}
	// The path's share of 50 req/s over 2 paths is 25.
	if got := st.Effective(knobs.RequestRate, "/a"); got != 250 {
		t.Fatalf("got %g", got)
	}
	_ = m.Stop("traffic-spike")
	if st.HasOverride(knobs.RequestRate, "/a") {
		t.Fatal("override kept after stop")
	}
}

func TestManualWinsAndStopsPreset(t *testing.T) {
	st, m, _ := setup(t)
	_ = m.Start("error-burst", d(0), nil)
	v := 2.0
	_ = st.Apply([]knobs.Change{{Key: knobs.Key{Name: knobs.ErrorRate}, Value: &v}}, 0)
	m.Tick()
	if running(m, "error-burst") {
		t.Fatal("preset with no knobs left must stop")
	}
	if got := st.Value(knobs.ErrorRate); got != 2 {
		t.Fatalf("manual value lost: %g", got)
	}
}

func TestPartialManualTakeover(t *testing.T) {
	st, m, _ := setup(t)
	_ = m.Start("latency-degradation", d(0), map[string]any{"factor": 10.0})
	v := 0.2
	_ = st.Apply([]knobs.Change{{Key: knobs.Key{Name: knobs.LatencySpread}, Value: &v}}, 0)
	m.Tick()
	if !running(m, "latency-degradation") {
		t.Fatal("must keep running while it controls a knob")
	}
	_ = m.Stop("latency-degradation")
	if st.Value(knobs.LatencyMedian) != 0.05 || st.Value(knobs.LatencySpread) != 0.2 {
		t.Fatalf("got median %g spread %g", st.Value(knobs.LatencyMedian), st.Value(knobs.LatencySpread))
	}
}

func TestFlapping(t *testing.T) {
	st, m, now := setup(t)
	_ = m.Start("flapping", d(0), map[string]any{"percent": 40.0, "interval": 10.0})
	var seen []float64
	for range 4 {
		m.Tick()
		seen = append(seen, st.Value(knobs.ErrorRate))
		*now = now.Add(10 * time.Second)
	}
	want := []float64{40, 1, 40, 1}
	for i := range want {
		if seen[i] != want[i] {
			t.Fatalf("got %v, want %v", seen, want)
		}
	}
}

func TestSeriesChurn(t *testing.T) {
	st, m, _ := setup(t)
	if err := m.Start("series-churn", nil, map[string]any{"remove": "/a", "add": "/c"}); err != nil {
		t.Fatal(err)
	}
	if p := st.Paths(); len(p) != 2 || p[0] != "/b" || p[1] != "/c" {
		t.Fatalf("got %v", p)
	}
	if running(m, "series-churn") {
		t.Fatal("instant preset must not stay running")
	}
}

func TestParamValidation(t *testing.T) {
	_, m, _ := setup(t)
	for name, params := range map[string]map[string]any{
		"unknown param": {"nope": 1.0},
		"out of range":  {"factor": 1000.0},
		"wrong type":    {"factor": "x"},
		"unknown path":  {"path": "/nope"},
	} {
		if err := m.Start("traffic-spike", nil, params); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if err := m.Start("outage", nil, map[string]any{"mode": "boom"}); err == nil {
		t.Error("bad select option accepted")
	}
	if err := m.Start("nope", nil, nil); err == nil {
		t.Error("unknown preset accepted")
	}
}

func TestConfiguredDefaults(t *testing.T) {
	st, _ := knobs.New(knobs.DefaultSpecs(knobs.GiB), nil, []string{"/a"})
	m, err := NewManager(st, map[string]Override{"traffic-spike": {Duration: d(time.Minute), Params: map[string]any{"factor": 2}}})
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Start("traffic-spike", nil, nil); err != nil {
		t.Fatal(err)
	}
	if st.Value(knobs.RequestRate) != 100 {
		t.Fatalf("configured factor not used: %g", st.Value(knobs.RequestRate))
	}
	if _, err := NewManager(st, map[string]Override{"nope": {}}); err == nil {
		t.Fatal("unknown preset in config accepted")
	}
}
