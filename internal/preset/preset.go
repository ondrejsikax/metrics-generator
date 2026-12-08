// Package preset implements scenarios as shortcuts that move knobs.
package preset

import (
	"fmt"
	"math"
	"slices"
	"sort"
	"sync"
	"time"

	"github.com/ondrejsikax/metrics-generator/internal/knobs"
)

type Param struct {
	Name    string   `json:"name"`
	Label   string   `json:"label"`
	Kind    string   `json:"kind"` // number, path or select
	Unit    string   `json:"unit,omitempty"`
	Help    string   `json:"help,omitempty"`
	Min     float64  `json:"min,omitempty"`
	Max     float64  `json:"max,omitempty"`
	Options []string `json:"options,omitempty"`
	Default any      `json:"default"` // float64 or string
}

type Def struct {
	Name            string        `json:"name"`
	Title           string        `json:"title"`
	Description     string        `json:"description"`
	Timed           bool          `json:"timed"`
	DefaultDuration time.Duration `json:"-"`
	Params          []Param       `json:"params"`
	Knobs           []string      `json:"knobs"`
	Queries         []knobs.Query `json:"queries"`
	Alert           string        `json:"alert"`

	start func(r *Run) error
	tick  func(r *Run, elapsed time.Duration)
}

// Run is a running preset.
type Run struct {
	def     *Def
	st      *knobs.State
	params  map[string]any
	Started time.Time
	Ends    time.Time // zero = until stopped
	claimed []knobs.Key
	saved   map[knobs.Key]float64
}

func (r *Run) num(name string) float64 { return r.params[name].(float64) }
func (r *Run) str(name string) string  { return r.params[name].(string) }

// claim takes a knob for this preset and sets it.
func (r *Run) claim(k knobs.Key, v float64, ramp time.Duration) error {
	if r.saved == nil {
		r.saved = map[knobs.Key]float64{}
	}
	if _, ok := r.saved[k]; !ok {
		r.saved[k] = r.st.Effective(k.Name, k.Path)
	}
	v = clamp(r.st, k.Name, v)
	if _, err := r.st.PresetSet(r.def.Name, k, v, ramp, true); err != nil {
		return err
	}
	if !slices.Contains(r.claimed, k) {
		r.claimed = append(r.claimed, k)
	}
	return nil
}

// update changes a knob the preset still owns.
func (r *Run) update(k knobs.Key, v float64) {
	_, _ = r.st.PresetSet(r.def.Name, k, clamp(r.st, k.Name, v), 0, false)
}

func (r *Run) owned() []string {
	var out []string
	for _, k := range r.claimed {
		if r.st.Owner(k) == r.def.Name {
			out = append(out, k.String())
		}
	}
	return out
}

func (r *Run) release() {
	for _, k := range r.claimed {
		r.st.Release(r.def.Name, k)
	}
}

func clamp(st *knobs.State, name string, v float64) float64 {
	for _, sp := range st.Specs() {
		if sp.Name == name {
			return min(max(v, sp.Min), sp.Max)
		}
	}
	return v
}

// pathKey returns the knob key for a path parameter: "" means the global knob.
func pathKey(name, path string) knobs.Key { return knobs.Key{Name: name, Path: path} }

// current returns the value a path actually gets for a knob. The global
// request rate is split across paths, so a path's share is rate / paths.
func current(st *knobs.State, k knobs.Key) float64 {
	if k.Path != "" && k.Name == knobs.RequestRate && !st.HasOverride(k.Name, k.Path) {
		return st.Value(knobs.RequestRate) / float64(max(1, len(st.Paths())))
	}
	return st.Effective(k.Name, k.Path)
}

// Override sets configured defaults of a preset.
type Override struct {
	Duration *time.Duration
	Params   map[string]any
}

type Manager struct {
	mu      sync.Mutex
	st      *knobs.State
	clock   func() time.Time
	defs    []*Def
	byName  map[string]*Def
	running map[string]*Run
}

func NewManager(st *knobs.State, overrides map[string]Override) (*Manager, error) {
	m := &Manager{st: st, clock: time.Now, byName: map[string]*Def{}, running: map[string]*Run{}}
	for _, d := range Defs() {
		m.defs = append(m.defs, d)
		m.byName[d.Name] = d
	}
	for name, o := range overrides {
		d, ok := m.byName[name]
		if !ok {
			return nil, fmt.Errorf("unknown preset %q", name)
		}
		if o.Duration != nil {
			d.DefaultDuration = *o.Duration
		}
		for pname, v := range o.Params {
			i := slices.IndexFunc(d.Params, func(p Param) bool { return p.Name == pname })
			if i < 0 {
				return nil, fmt.Errorf("preset %q: unknown param %q", name, pname)
			}
			if n, ok := v.(int); ok {
				v = float64(n)
			}
			d.Params[i].Default = v
		}
	}
	return m, nil
}

// SetClock replaces the time source, for tests.
func (m *Manager) SetClock(clock func() time.Time) { m.clock = clock }

func (m *Manager) params(d *Def, in map[string]any) (map[string]any, error) {
	out := map[string]any{}
	for name := range in {
		if !slices.ContainsFunc(d.Params, func(p Param) bool { return p.Name == name }) {
			return nil, fmt.Errorf("preset %q: unknown param %q", d.Name, name)
		}
	}
	for _, p := range d.Params {
		v, ok := in[p.Name]
		if !ok || v == nil {
			v = p.Default
		}
		switch p.Kind {
		case "number":
			f, ok := v.(float64)
			if !ok || math.IsNaN(f) || f < p.Min || f > p.Max {
				return nil, fmt.Errorf("param %q: must be a number in [%g, %g]", p.Name, p.Min, p.Max)
			}
		case "path":
			s, ok := v.(string)
			if !ok || (s != "" && !slices.Contains(m.st.Paths(), s)) {
				return nil, fmt.Errorf("param %q: unknown path %v", p.Name, v)
			}
		case "newpath":
			if _, ok := v.(string); !ok {
				return nil, fmt.Errorf("param %q: must be a string", p.Name)
			}
		case "select":
			s, ok := v.(string)
			if !ok || !slices.Contains(p.Options, s) {
				return nil, fmt.Errorf("param %q: must be one of %v", p.Name, p.Options)
			}
		}
		out[p.Name] = v
	}
	return out, nil
}

// Start starts a preset; a running instance of it is stopped first. A nil
// duration uses the preset's default, 0 means until stopped.
func (m *Manager) Start(name string, duration *time.Duration, params map[string]any) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	d, ok := m.byName[name]
	if !ok {
		return fmt.Errorf("unknown preset %q", name)
	}
	p, err := m.params(d, params)
	if err != nil {
		return err
	}
	if old, ok := m.running[name]; ok {
		old.release()
		delete(m.running, name)
	}
	now := m.clock()
	r := &Run{def: d, st: m.st, params: p, Started: now}
	dur := d.DefaultDuration
	if duration != nil {
		dur = *duration
	}
	if dur < 0 {
		return fmt.Errorf("duration must not be negative")
	}
	if dur > 0 {
		r.Ends = now.Add(dur)
	}
	if err := d.start(r); err != nil {
		r.release()
		return err
	}
	if d.Timed {
		m.running[name] = r
	}
	return nil
}

func (m *Manager) Stop(name string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	r, ok := m.running[name]
	if !ok {
		if _, known := m.byName[name]; !known {
			return fmt.Errorf("unknown preset %q", name)
		}
		return nil
	}
	r.release()
	delete(m.running, name)
	return nil
}

func (m *Manager) StopAll() {
	m.mu.Lock()
	defer m.mu.Unlock()
	for name, r := range m.running {
		r.release()
		delete(m.running, name)
	}
}

// Tick runs time-based presets and stops expired ones and ones that no
// longer control any knob because they were all changed by hand.
func (m *Manager) Tick() {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := m.clock()
	for name, r := range m.running {
		if (!r.Ends.IsZero() && !now.Before(r.Ends)) || len(r.owned()) == 0 {
			r.release()
			delete(m.running, name)
			continue
		}
		if r.def.tick != nil {
			r.def.tick(r, now.Sub(r.Started))
		}
	}
}

type Status struct {
	Running  bool           `json:"running"`
	Started  *time.Time     `json:"started,omitempty"`
	Ends     *time.Time     `json:"ends,omitempty"`
	Params   map[string]any `json:"params,omitempty"`
	Controls []string       `json:"controls,omitempty"`
}

type Info struct {
	*Def
	DefaultDuration string `json:"default_duration"`
	Status          Status `json:"status"`
}

func (m *Manager) List() []Info {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]Info, 0, len(m.defs))
	for _, d := range m.defs {
		info := Info{Def: d, DefaultDuration: d.DefaultDuration.String()}
		if r, ok := m.running[d.Name]; ok {
			started := r.Started
			info.Status = Status{Running: true, Started: &started, Params: r.params, Controls: r.owned()}
			if !r.Ends.IsZero() {
				ends := r.Ends
				info.Status.Ends = &ends
			}
			sort.Strings(info.Status.Controls)
		}
		out = append(out, info)
	}
	return out
}
