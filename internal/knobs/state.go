package knobs

import (
	"fmt"
	"maps"
	"math"
	"slices"
	"strings"
	"sync"
	"time"
)

// Key addresses a knob: a global knob when Path is empty, otherwise the
// override of that knob for one path.
type Key struct {
	Name string
	Path string
}

func (k Key) String() string {
	if k.Path == "" {
		return k.Name
	}
	return k.Name + "@" + k.Path
}

// ParseKey parses "name" or "name@/path".
func ParseKey(s string) Key {
	name, path, _ := strings.Cut(s, "@")
	return Key{Name: name, Path: path}
}

type ramp struct {
	from, to float64
	start    time.Time
	dur      time.Duration
}

// State is the live knob state. It is safe for concurrent use.
type State struct {
	mu        sync.RWMutex
	clock     func() time.Time
	specs     []Spec
	byName    map[string]Spec
	defaults  map[string]float64
	defPaths  []string
	values    map[string]float64
	paths     []string
	overrides map[string]map[string]float64 // path -> knob -> value
	ramps     map[Key]ramp
	owners    map[Key]string   // knob controlled by a running preset
	orig      map[Key]*float64 // value before a preset took the knob, nil = no override existed
}

// New creates the state. defaults overrides the specs' defaults by knob name.
func New(specs []Spec, defaults map[string]float64, paths []string) (*State, error) {
	s := &State{
		clock:  time.Now,
		specs:  specs,
		byName: map[string]Spec{},
	}
	for _, sp := range specs {
		s.byName[sp.Name] = sp
	}
	s.defaults = map[string]float64{}
	for _, sp := range specs {
		s.defaults[sp.Name] = sp.Default
	}
	for name, v := range defaults {
		if err := s.validate(Key{Name: name}, v); err != nil {
			return nil, fmt.Errorf("default for %w", err)
		}
		s.defaults[name] = v
	}
	if err := validatePaths(paths); err != nil {
		return nil, err
	}
	s.defPaths = slices.Clone(paths)
	s.reset()
	return s, nil
}

// SetClock replaces the time source, for tests.
func (s *State) SetClock(clock func() time.Time) { s.clock = clock }

func (s *State) Specs() []Spec { return s.specs }

func (s *State) reset() {
	s.values = map[string]float64{}
	for k, v := range s.defaults {
		s.values[k] = v
	}
	s.paths = slices.Clone(s.defPaths)
	s.overrides = map[string]map[string]float64{}
	s.ramps = map[Key]ramp{}
	s.owners = map[Key]string{}
	s.orig = map[Key]*float64{}
}

// Reset returns every knob and the paths to the configured defaults and
// drops all per-path overrides, ramps and preset ownership.
func (s *State) Reset() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reset()
}

func (s *State) validate(k Key, v float64) error {
	sp, ok := s.byName[k.Name]
	if !ok {
		return fmt.Errorf("unknown knob %q", k.Name)
	}
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return fmt.Errorf("knob %q: value must be a finite number", k.Name)
	}
	if v < sp.Min || v > sp.Max {
		return fmt.Errorf("knob %q: value %g outside [%g, %g]", k.Name, v, sp.Min, sp.Max)
	}
	if k.Path != "" {
		if !sp.PerPath {
			return fmt.Errorf("knob %q cannot be overridden per path", k.Name)
		}
		if !slices.Contains(s.paths, k.Path) {
			return fmt.Errorf("unknown path %q", k.Path)
		}
	}
	if sp.Options != nil && v != math.Trunc(v) {
		return fmt.Errorf("knob %q: value must be an option index", k.Name)
	}
	return nil
}

func validatePaths(paths []string) error {
	seen := map[string]bool{}
	for _, p := range paths {
		if !strings.HasPrefix(p, "/") || strings.ContainsAny(p, " @\"\\\n") {
			return fmt.Errorf("invalid path %q: must start with / and contain no spaces, @, quotes or backslashes", p)
		}
		if seen[p] {
			return fmt.Errorf("duplicate path %q", p)
		}
		seen[p] = true
	}
	return nil
}

// raw returns the stored value of a key and whether it is set
// (an override may be unset, then the global value applies).
func (s *State) raw(k Key) (float64, bool) {
	if k.Path == "" {
		v, ok := s.values[k.Name]
		return v, ok
	}
	v, ok := s.overrides[k.Path][k.Name]
	return v, ok
}

func (s *State) store(k Key, v float64) {
	if k.Path == "" {
		s.values[k.Name] = v
		return
	}
	if s.overrides[k.Path] == nil {
		s.overrides[k.Path] = map[string]float64{}
	}
	s.overrides[k.Path][k.Name] = v
}

func (s *State) unset(k Key) {
	if k.Path == "" {
		return
	}
	delete(s.overrides[k.Path], k.Name)
	if len(s.overrides[k.Path]) == 0 {
		delete(s.overrides, k.Path)
	}
}

// set stores a value, immediately or as a ramp from the current effective value.
func (s *State) set(k Key, v float64, rampDur time.Duration) {
	delete(s.ramps, k)
	if rampDur <= 0 {
		s.store(k, v)
		return
	}
	from := s.effective(k.Name, k.Path)
	s.store(k, from)
	s.ramps[k] = ramp{from: from, to: v, start: s.clock(), dur: rampDur}
}

// Value returns the global value of a knob.
func (s *State) Value(name string) float64 {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.values[name]
}

// Effective returns the value of a knob for a path: its override if set,
// otherwise the global value.
func (s *State) Effective(name, path string) float64 {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.effective(name, path)
}

func (s *State) effective(name, path string) float64 {
	if v, ok := s.overrides[path][name]; ok {
		return v
	}
	return s.values[name]
}

// HasOverride reports whether a path has its own value for a knob.
func (s *State) HasOverride(name, path string) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	_, ok := s.overrides[path][name]
	return ok
}

func (s *State) Paths() []string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return slices.Clone(s.paths)
}

// Change is one manual knob change. A nil Value removes a per-path override.
type Change struct {
	Key   Key
	Value *float64
}

// Apply makes manual changes atomically: either all are valid and applied, or none.
// A manual change takes the knob away from any preset controlling it ("manual wins").
func (s *State) Apply(changes []Change, rampDur time.Duration) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, c := range changes {
		if c.Value == nil {
			if c.Key.Path == "" {
				return fmt.Errorf("knob %q: only a per-path override can be removed", c.Key.Name)
			}
			if _, ok := s.byName[c.Key.Name]; !ok {
				return fmt.Errorf("unknown knob %q", c.Key.Name)
			}
			continue
		}
		if err := s.validate(c.Key, *c.Value); err != nil {
			return err
		}
	}
	for _, c := range changes {
		delete(s.owners, c.Key)
		delete(s.orig, c.Key)
		if c.Value == nil {
			delete(s.ramps, c.Key)
			s.unset(c.Key)
			continue
		}
		r := rampDur
		if s.byName[c.Key.Name].Options != nil {
			r = 0 // select knobs jump
		}
		s.set(c.Key, *c.Value, r)
	}
	return nil
}

// SetPaths replaces the list of paths. Overrides, ramps and ownership of
// removed paths are dropped.
func (s *State) SetPaths(paths []string) error {
	if err := validatePaths(paths); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.paths = slices.Clone(paths)
	for p := range s.overrides {
		if !slices.Contains(paths, p) {
			delete(s.overrides, p)
		}
	}
	gone := func(k Key) bool { return k.Path != "" && !slices.Contains(paths, k.Path) }
	maps.DeleteFunc(s.owners, func(k Key, _ string) bool { return gone(k) })
	maps.DeleteFunc(s.ramps, func(k Key, _ ramp) bool { return gone(k) })
	maps.DeleteFunc(s.orig, func(k Key, _ *float64) bool { return gone(k) })
	return nil
}

// Advance moves ramps forward and applies the memory and disk slopes.
// dt is the elapsed time in seconds since the previous call.
func (s *State) Advance(dt float64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.clock()
	for k, r := range s.ramps {
		p := float64(now.Sub(r.start)) / float64(r.dur)
		if p >= 1 {
			s.store(k, r.to)
			delete(s.ramps, k)
			continue
		}
		s.store(k, r.from+(r.to-r.from)*p)
	}
	s.slope(MemoryBytes, s.values[MemorySlope]*dt)
	s.slope(DiskFreeBytes, -s.values[DiskSlope]*dt)
}

func (s *State) slope(name string, delta float64) {
	if delta == 0 {
		return
	}
	if _, ramping := s.ramps[Key{Name: name}]; ramping {
		return
	}
	sp := s.byName[name]
	s.values[name] = min(max(s.values[name]+delta, sp.Min), sp.Max)
}

// PresetSet sets a knob on behalf of a preset. With claim, the preset takes the
// knob (even from another preset) and the value before it is remembered for
// Release. Without claim the set only happens while the preset still owns the
// knob, so a manual change in the meantime wins. It reports whether it set the value.
func (s *State) PresetSet(owner string, k Key, v float64, rampDur time.Duration, claim bool) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.validate(k, v); err != nil {
		return false, err
	}
	cur, isOwned := s.owners[k]
	if !claim && cur != owner {
		return false, nil
	}
	if claim && !isOwned {
		if old, ok := s.raw(k); ok {
			if r, ramping := s.ramps[k]; ramping {
				old = r.to
			}
			s.orig[k] = &old
		} else {
			s.orig[k] = nil
		}
	}
	s.owners[k] = owner
	s.set(k, v, rampDur)
	return true, nil
}

// Release gives a knob back if the preset still owns it, restoring the value
// it had before the first preset took it.
func (s *State) Release(owner string, k Key) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.owners[k] != owner {
		return
	}
	orig := s.orig[k]
	delete(s.owners, k)
	delete(s.orig, k)
	delete(s.ramps, k)
	if orig == nil {
		s.unset(k)
		return
	}
	s.store(k, *orig)
}

// Owner returns the preset controlling a knob, or "".
func (s *State) Owner(k Key) string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.owners[k]
}

type RampInfo struct {
	To     float64   `json:"to"`
	EndsAt time.Time `json:"ends_at"`
}

// Snapshot is the JSON view of the state.
type Snapshot struct {
	Values    map[string]float64            `json:"values"`
	Paths     []string                      `json:"paths"`
	Overrides map[string]map[string]float64 `json:"overrides"`
	Owners    map[string]string             `json:"owners"`
	Ramps     map[string]RampInfo           `json:"ramps"`
}

func (s *State) Snapshot() Snapshot {
	s.mu.RLock()
	defer s.mu.RUnlock()
	snap := Snapshot{
		Values:    map[string]float64{},
		Paths:     slices.Clone(s.paths),
		Overrides: map[string]map[string]float64{},
		Owners:    map[string]string{},
		Ramps:     map[string]RampInfo{},
	}
	for k, v := range s.values {
		snap.Values[k] = v
	}
	for p, m := range s.overrides {
		snap.Overrides[p] = map[string]float64{}
		for k, v := range m {
			snap.Overrides[p][k] = v
		}
	}
	for k, o := range s.owners {
		snap.Owners[k.String()] = o
	}
	for k, r := range s.ramps {
		snap.Ramps[k.String()] = RampInfo{To: r.to, EndsAt: r.start.Add(r.dur)}
	}
	return snap
}

// Default returns the configured default of a knob.
func (s *State) Default(name string) float64 {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.defaults[name]
}
