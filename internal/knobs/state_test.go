package knobs

import (
	"testing"
	"time"
)

func newState(t *testing.T) (*State, *time.Time) {
	t.Helper()
	st, err := New(DefaultSpecs(100*GiB), nil, []string{"/a", "/b"})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Unix(1000, 0)
	st.SetClock(func() time.Time { return now })
	return st, &now
}

func f(v float64) *float64 { return &v }

func TestApplyIsAtomic(t *testing.T) {
	st, _ := newState(t)
	err := st.Apply([]Change{
		{Key: Key{Name: RequestRate}, Value: f(100)},
		{Key: Key{Name: ErrorRate}, Value: f(150)},
	}, 0)
	if err == nil {
		t.Fatal("expected an error for error_rate 150")
	}
	if got := st.Value(RequestRate); got != 50 {
		t.Fatalf("request_rate changed despite the error: %g", got)
	}
}

func TestApplyValidation(t *testing.T) {
	st, _ := newState(t)
	for name, c := range map[string]Change{
		"unknown knob":        {Key: Key{Name: "nope"}, Value: f(1)},
		"unknown path":        {Key: Key{Name: RequestRate, Path: "/nope"}, Value: f(1)},
		"not per path":        {Key: Key{Name: Noise, Path: "/a"}, Value: f(1)},
		"option index":        {Key: Key{Name: TargetDown}, Value: f(1.5)},
		"remove global":       {Key: Key{Name: RequestRate}},
		"below minimum":       {Key: Key{Name: LatencyMedian}, Value: f(0)},
		"above slider max ok": {Key: Key{Name: RequestRate}, Value: f(5000)},
	} {
		err := st.Apply([]Change{c}, 0)
		if (err == nil) != (name == "above slider max ok") {
			t.Errorf("%s: unexpected error result: %v", name, err)
		}
	}
}

func TestOverrides(t *testing.T) {
	st, _ := newState(t)
	if err := st.Apply([]Change{{Key: Key{Name: LatencyMedian, Path: "/a"}, Value: f(2)}}, 0); err != nil {
		t.Fatal(err)
	}
	if got := st.Effective(LatencyMedian, "/a"); got != 2 {
		t.Fatalf("override: got %g", got)
	}
	if got := st.Effective(LatencyMedian, "/b"); got != 0.05 {
		t.Fatalf("inherited: got %g", got)
	}
	if err := st.Apply([]Change{{Key: Key{Name: LatencyMedian, Path: "/a"}}}, 0); err != nil {
		t.Fatal(err)
	}
	if st.HasOverride(LatencyMedian, "/a") {
		t.Fatal("override not removed")
	}
}

func TestSetPathsDropsOverrides(t *testing.T) {
	st, _ := newState(t)
	_ = st.Apply([]Change{{Key: Key{Name: ErrorRate, Path: "/b"}, Value: f(50)}}, 0)
	if err := st.SetPaths([]string{"/a", "/c"}); err != nil {
		t.Fatal(err)
	}
	if len(st.Snapshot().Overrides) != 0 {
		t.Fatal("override of the removed path kept")
	}
	if err := st.SetPaths([]string{"/a", "/a"}); err == nil {
		t.Fatal("duplicate paths accepted")
	}
	if err := st.SetPaths([]string{"no-slash"}); err == nil {
		t.Fatal("invalid path accepted")
	}
}

func TestRamp(t *testing.T) {
	st, now := newState(t)
	_ = st.Apply([]Change{{Key: Key{Name: RequestRate}, Value: f(150)}}, 10*time.Second)
	if got := st.Value(RequestRate); got != 50 {
		t.Fatalf("ramp start: got %g", got)
	}
	*now = now.Add(5 * time.Second)
	st.Advance(5)
	if got := st.Value(RequestRate); got != 100 {
		t.Fatalf("ramp half way: got %g", got)
	}
	*now = now.Add(6 * time.Second)
	st.Advance(6)
	if got := st.Value(RequestRate); got != 150 {
		t.Fatalf("ramp end: got %g", got)
	}
	if len(st.Snapshot().Ramps) != 0 {
		t.Fatal("finished ramp kept")
	}
}

func TestSlopes(t *testing.T) {
	st, _ := newState(t)
	_ = st.Apply([]Change{
		{Key: Key{Name: MemorySlope}, Value: f(MiB)},
		{Key: Key{Name: DiskSlope}, Value: f(GiB)},
		{Key: Key{Name: DiskFreeBytes}, Value: f(1.5 * GiB)},
	}, 0)
	st.Advance(10)
	if got := st.Value(MemoryBytes); got != 256*MiB+10*MiB {
		t.Fatalf("memory: got %g", got)
	}
	if got := st.Value(DiskFreeBytes); got != 0 {
		t.Fatalf("disk free must stop at 0, got %g", got)
	}
}

func TestPresetOwnershipAndManualWins(t *testing.T) {
	st, _ := newState(t)
	k := Key{Name: ErrorRate}
	if ok, err := st.PresetSet("burst", k, 20, 0, true); !ok || err != nil {
		t.Fatalf("claim failed: %v %v", ok, err)
	}
	if st.Owner(k) != "burst" || st.Value(ErrorRate) != 20 {
		t.Fatal("preset did not take the knob")
	}
	// A manual change takes the knob back.
	_ = st.Apply([]Change{{Key: k, Value: f(3)}}, 0)
	if st.Owner(k) != "" {
		t.Fatal("manual change did not take the knob from the preset")
	}
	if ok, _ := st.PresetSet("burst", k, 20, 0, false); ok {
		t.Fatal("preset changed a knob it no longer owns")
	}
	st.Release("burst", k)
	if got := st.Value(ErrorRate); got != 3 {
		t.Fatalf("release must not undo the manual value, got %g", got)
	}
}

func TestReleaseRestoresOriginal(t *testing.T) {
	st, _ := newState(t)
	g := Key{Name: RequestRate}
	_, _ = st.PresetSet("a", g, 100, 0, true)
	_, _ = st.PresetSet("b", g, 300, 0, true) // b takes it over from a
	st.Release("a", g)                        // a no longer owns it: no-op
	if got := st.Value(RequestRate); got != 300 {
		t.Fatalf("got %g", got)
	}
	st.Release("b", g)
	if got := st.Value(RequestRate); got != 50 {
		t.Fatalf("must restore the value before the first preset, got %g", got)
	}

	p := Key{Name: RequestRate, Path: "/a"}
	_, _ = st.PresetSet("a", p, 100, 0, true)
	st.Release("a", p)
	if st.HasOverride(RequestRate, "/a") {
		t.Fatal("releasing a preset-created override must remove it")
	}
}

func TestReset(t *testing.T) {
	st, _ := newState(t)
	_ = st.Apply([]Change{{Key: Key{Name: ErrorRate, Path: "/a"}, Value: f(10)}, {Key: Key{Name: Noise}, Value: f(1)}}, 0)
	_ = st.SetPaths([]string{"/x"})
	st.Reset()
	snap := st.Snapshot()
	if len(snap.Overrides) != 0 || snap.Values[Noise] != 0.1 || len(snap.Paths) != 2 {
		t.Fatalf("not reset: %+v", snap)
	}
}

func TestConfiguredDefaults(t *testing.T) {
	st, err := New(DefaultSpecs(GiB), map[string]float64{RequestRate: 7}, []string{"/a"})
	if err != nil {
		t.Fatal(err)
	}
	if st.Value(RequestRate) != 7 || st.Default(RequestRate) != 7 {
		t.Fatal("configured default not used")
	}
	if _, err := New(DefaultSpecs(GiB), map[string]float64{"nope": 1}, []string{"/a"}); err == nil {
		t.Fatal("unknown knob in defaults accepted")
	}
}
