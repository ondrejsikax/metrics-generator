// Package api serves /metrics, the REST API and the health endpoints.
package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"time"

	"github.com/ondrejsikax/metrics-generator/internal/knobs"
	"github.com/ondrejsikax/metrics-generator/internal/preset"
	"github.com/ondrejsikax/metrics-generator/internal/sim"
)

type Server struct {
	Knobs   *knobs.State
	Sim     *sim.Sim
	Presets *preset.Manager
	Metrics http.Handler // the promhttp handler
	UI      http.Handler
	Version string
	Commit  string
	// HangLimit caps how long /metrics hangs when the target is down in hang mode.
	HangLimit time.Duration
}

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /metrics", s.metrics)
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) { fmt.Fprintln(w, "ok") })
	mux.HandleFunc("GET /version", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"version": s.Version, "commit": s.Commit})
	})
	mux.HandleFunc("GET /api/knobs", s.getKnobs)
	mux.HandleFunc("PATCH /api/knobs", s.patchKnobs)
	mux.HandleFunc("POST /api/knobs/reset", s.resetKnobs)
	mux.HandleFunc("POST /api/restart", s.restart)
	mux.HandleFunc("GET /api/presets", s.listPresets)
	mux.HandleFunc("POST /api/presets/{name}/start", s.startPreset)
	mux.HandleFunc("POST /api/presets/{name}/stop", s.stopPreset)
	mux.HandleFunc("GET /api/state", s.state)
	if s.UI != nil {
		mux.Handle("/", s.UI)
	}
	return mux
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, code int, err error) {
	writeJSON(w, code, map[string]string{"error": err.Error()})
}

func (s *Server) metrics(w http.ResponseWriter, r *http.Request) {
	limit := s.HangLimit
	if limit <= 0 {
		limit = 10 * time.Minute
	}
	deadline := time.After(limit)
	for {
		switch s.Knobs.Value(knobs.TargetDown) {
		case knobs.Target500:
			http.Error(w, "simulated outage (target_down = 500)", http.StatusInternalServerError)
			return
		case knobs.TargetHang:
			// Hang until the scraper gives up, the knob is turned back, or the limit.
			select {
			case <-r.Context().Done():
				return
			case <-deadline:
				http.Error(w, "simulated outage (target_down = hang)", http.StatusServiceUnavailable)
				return
			case <-time.After(200 * time.Millisecond):
				continue
			}
		}
		s.Metrics.ServeHTTP(w, r)
		return
	}
}

type knobsResponse struct {
	knobs.Snapshot
	Specs  []knobs.Spec  `json:"specs"`
	Groups []knobs.Group `json:"groups"`
}

func (s *Server) getKnobs(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, knobsResponse{Snapshot: s.Knobs.Snapshot(), Specs: s.Knobs.Specs(), Groups: knobs.Groups})
}

// PatchRequest changes knobs. Values may be numbers, or option names for
// select knobs (for example "target_down": "500"). A null override removes it.
type PatchRequest struct {
	Values    map[string]json.RawMessage            `json:"values"`
	Overrides map[string]map[string]json.RawMessage `json:"overrides"`
	Paths     []string                              `json:"paths"`
	Ramp      string                                `json:"ramp"`
}

func (s *Server) value(name string, raw json.RawMessage) (*float64, error) {
	if string(raw) == "null" {
		return nil, nil
	}
	var f float64
	if err := json.Unmarshal(raw, &f); err == nil {
		return &f, nil
	}
	var str string
	if err := json.Unmarshal(raw, &str); err != nil {
		return nil, fmt.Errorf("knob %q: value must be a number or an option name", name)
	}
	for _, sp := range s.Knobs.Specs() {
		if sp.Name != name {
			continue
		}
		if i := slices.Index(sp.Options, str); i >= 0 {
			f = float64(i)
			return &f, nil
		}
		if f, err := strconv.ParseFloat(str, 64); err == nil && sp.Options == nil {
			return &f, nil
		}
		return nil, fmt.Errorf("knob %q: unknown option %q (options: %v)", name, str, sp.Options)
	}
	return nil, fmt.Errorf("unknown knob %q", name)
}

func (s *Server) patchKnobs(w http.ResponseWriter, r *http.Request) {
	var req PatchRequest
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, fmt.Errorf("invalid JSON: %w", err))
		return
	}
	var ramp time.Duration
	if req.Ramp != "" {
		var err error
		if ramp, err = time.ParseDuration(req.Ramp); err != nil || ramp < 0 {
			writeError(w, http.StatusBadRequest, fmt.Errorf("invalid ramp %q", req.Ramp))
			return
		}
	}
	var changes []knobs.Change
	for name, raw := range req.Values {
		v, err := s.value(name, raw)
		if err == nil && v == nil {
			err = fmt.Errorf("knob %q: value must not be null", name)
		}
		if err != nil {
			writeError(w, http.StatusBadRequest, err)
			return
		}
		changes = append(changes, knobs.Change{Key: knobs.Key{Name: name}, Value: v})
	}
	for path, m := range req.Overrides {
		for name, raw := range m {
			v, err := s.value(name, raw)
			if err != nil {
				writeError(w, http.StatusBadRequest, err)
				return
			}
			changes = append(changes, knobs.Change{Key: knobs.Key{Name: name, Path: path}, Value: v})
		}
	}
	oldPaths := s.Knobs.Paths()
	if req.Paths != nil {
		if len(req.Paths) == 0 {
			writeError(w, http.StatusBadRequest, fmt.Errorf("at least one path is needed"))
			return
		}
		if err := s.Knobs.SetPaths(req.Paths); err != nil {
			writeError(w, http.StatusBadRequest, err)
			return
		}
	}
	if err := s.Knobs.Apply(changes, ramp); err != nil {
		_ = s.Knobs.SetPaths(oldPaths)
		writeError(w, http.StatusBadRequest, err)
		return
	}
	s.getKnobs(w, r)
}

func (s *Server) resetKnobs(w http.ResponseWriter, r *http.Request) {
	s.Presets.StopAll()
	s.Knobs.Reset()
	s.getKnobs(w, r)
}

func (s *Server) restart(w http.ResponseWriter, r *http.Request) {
	s.Sim.Restart()
	writeJSON(w, http.StatusOK, map[string]string{"status": "restarted"})
}

func (s *Server) listPresets(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.Presets.List())
}

type StartRequest struct {
	Duration *string        `json:"duration"`
	Params   map[string]any `json:"params"`
}

func (s *Server) startPreset(w http.ResponseWriter, r *http.Request) {
	var req StartRequest
	if r.ContentLength != 0 {
		dec := json.NewDecoder(r.Body)
		dec.DisallowUnknownFields()
		if err := dec.Decode(&req); err != nil {
			writeError(w, http.StatusBadRequest, fmt.Errorf("invalid JSON: %w", err))
			return
		}
	}
	var dur *time.Duration
	if req.Duration != nil && *req.Duration != "" {
		d, err := time.ParseDuration(*req.Duration)
		if err != nil {
			writeError(w, http.StatusBadRequest, fmt.Errorf("invalid duration %q", *req.Duration))
			return
		}
		dur = &d
	}
	if err := s.Presets.Start(r.PathValue("name"), dur, req.Params); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	s.listPresets(w, r)
}

func (s *Server) stopPreset(w http.ResponseWriter, r *http.Request) {
	if err := s.Presets.Stop(r.PathValue("name")); err != nil {
		writeError(w, http.StatusNotFound, err)
		return
	}
	s.listPresets(w, r)
}

func (s *Server) state(w http.ResponseWriter, r *http.Request) {
	var since int64
	if v := r.URL.Query().Get("since"); v != "" {
		var err error
		if since, err = strconv.ParseInt(v, 10, 64); err != nil {
			writeError(w, http.StatusBadRequest, fmt.Errorf("invalid since %q", v))
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"points": s.Sim.History(since)})
}
