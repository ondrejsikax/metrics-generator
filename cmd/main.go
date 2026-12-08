// Package cmd wires the configuration, simulation, presets, API and UI together.
package cmd

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/ondrejsikax/metrics-generator/internal/api"
	"github.com/ondrejsikax/metrics-generator/internal/config"
	"github.com/ondrejsikax/metrics-generator/internal/knobs"
	"github.com/ondrejsikax/metrics-generator/internal/preset"
	"github.com/ondrejsikax/metrics-generator/internal/sim"
	"github.com/ondrejsikax/metrics-generator/internal/ui"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

// Set at build time with -ldflags "-X github.com/ondrejsikax/metrics-generator/cmd.version=...".
var (
	version = "dev"
	commit  = "none"
)

func Main(args []string) int {
	cfg, err := config.Load(args, os.Getenv, os.Stderr)
	if errors.Is(err, flag.ErrHelp) {
		return 0
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		return 2
	}
	if cfg.ShowVersion {
		fmt.Printf("metrics-generator %s (%s)\n", version, commit)
		return 0
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := Run(ctx, cfg); err != nil {
		slog.Error("exiting", "err", err)
		return 1
	}
	return 0
}

// New builds the server from the configuration.
func New(cfg config.Config) (*api.Server, func(ctx context.Context), error) {
	st, err := knobs.New(knobs.DefaultSpecs(cfg.DiskSizeBytes), cfg.Knobs, cfg.Paths)
	if err != nil {
		return nil, nil, fmt.Errorf("knobs: %w", err)
	}
	overrides := map[string]preset.Override{}
	for name, p := range cfg.Presets {
		overrides[name] = preset.Override{Duration: p.Duration, Params: p.Params}
	}
	presets, err := preset.NewManager(st, overrides)
	if err != nil {
		return nil, nil, fmt.Errorf("presets: %w", err)
	}
	s, err := sim.New(st, sim.Options{
		Methods:           cfg.Methods,
		Buckets:           cfg.HistogramBuckets,
		SeasonalityPeriod: cfg.SeasonalityPeriod,
		DiskSize:          cfg.DiskSizeBytes,
		Version:           version,
		Commit:            commit,
		HistorySize:       int((15 * time.Minute) / cfg.Tick),
	}, time.Now())
	if err != nil {
		return nil, nil, fmt.Errorf("simulation: %w", err)
	}

	reg := prometheus.NewRegistry()
	labels := prometheus.Labels{}
	for k, v := range map[string]string{"instance": cfg.Instance, "service": cfg.Service, "env": cfg.Env} {
		if v != "" {
			labels[k] = v
		}
	}
	r := prometheus.WrapRegistererWith(labels, reg)
	r.MustRegister(s)
	if cfg.GoCollector {
		r.MustRegister(collectors.NewGoCollector(), collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}))
	}

	srv := &api.Server{
		Knobs:   st,
		Sim:     s,
		Presets: presets,
		Metrics: promhttp.HandlerFor(reg, promhttp.HandlerOpts{}),
		Version: version,
		Commit:  commit,
	}
	srv.UI = ui.Handler(ui.Info{
		Instance: cfg.Instance, Service: cfg.Service, Env: cfg.Env,
		Version: version, PrometheusURL: cfg.PrometheusURL,
	}, st, presets)

	loop := func(ctx context.Context) {
		t := time.NewTicker(cfg.Tick)
		defer t.Stop()
		last := time.Now()
		for {
			select {
			case <-ctx.Done():
				return
			case now := <-t.C:
				dt := now.Sub(last).Seconds()
				last = now
				st.Advance(dt)
				presets.Tick()
				s.Step(now, dt)
			}
		}
	}
	return srv, loop, nil
}

func Run(ctx context.Context, cfg config.Config) error {
	srv, loop, err := New(cfg)
	if err != nil {
		return err
	}
	go loop(ctx)

	hs := &http.Server{Addr: cfg.Listen, Handler: srv.Handler(), ReadHeaderTimeout: 10 * time.Second}
	errc := make(chan error, 1)
	go func() { errc <- hs.ListenAndServe() }()
	slog.Info("metrics-generator started", "listen", cfg.Listen, "version", version)
	select {
	case err := <-errc:
		return err
	case <-ctx.Done():
	}
	shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return hs.Shutdown(shutdown)
}
