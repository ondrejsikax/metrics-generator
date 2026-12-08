// Package config loads the configuration. Precedence: flags, then
// environment variables (MG_*), then the YAML config file, then defaults.
package config

import (
	"bytes"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"slices"
	"strconv"
	"time"

	"go.yaml.in/yaml/v3"
)

type PresetConfig struct {
	Duration *time.Duration `yaml:"duration"`
	Params   map[string]any `yaml:"params"`
}

type Config struct {
	Listen            string                  `yaml:"listen"`
	Tick              time.Duration           `yaml:"tick"`
	Instance          string                  `yaml:"instance"`
	Service           string                  `yaml:"service"`
	Env               string                  `yaml:"env"`
	PrometheusURL     string                  `yaml:"prometheus_url"`
	GoCollector       bool                    `yaml:"go_collector"`
	SeasonalityPeriod time.Duration           `yaml:"seasonality_period"`
	Methods           map[string]float64      `yaml:"methods"`
	Paths             []string                `yaml:"paths"`
	HistogramBuckets  []float64               `yaml:"histogram_buckets"`
	DiskSizeBytes     float64                 `yaml:"disk_size_bytes"`
	Knobs             map[string]float64      `yaml:"knobs"`
	Presets           map[string]PresetConfig `yaml:"presets"`

	ShowVersion bool `yaml:"-"`
}

func Defaults() Config {
	return Config{
		Listen:            ":8000",
		Tick:              time.Second,
		PrometheusURL:     "http://localhost:9090",
		SeasonalityPeriod: time.Hour,
		Methods:           map[string]float64{"GET": 70, "POST": 20, "PUT": 5, "DELETE": 5},
		Paths:             []string{"/api/users", "/api/orders", "/api/products", "/api/checkout"},
		HistogramBuckets:  []float64{0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10},
		DiskSizeBytes:     100 * (1 << 30),
	}
}

type setting struct {
	flag, env, usage string
	bool             bool
	set              func(*Config, string) error
}

func str(f func(*Config) *string) func(*Config, string) error {
	return func(c *Config, v string) error { *f(c) = v; return nil }
}

func dur(f func(*Config) *time.Duration) func(*Config, string) error {
	return func(c *Config, v string) error {
		d, err := time.ParseDuration(v)
		*f(c) = d
		return err
	}
}

var settings = []setting{
	{flag: "listen", env: "MG_LISTEN", usage: "listen address (default :8000)", set: str(func(c *Config) *string { return &c.Listen })},
	{flag: "tick", env: "MG_TICK", usage: "simulation tick interval (default 1s)", set: dur(func(c *Config) *time.Duration { return &c.Tick })},
	{flag: "instance", env: "MG_INSTANCE", usage: "instance label added to all metrics (default none, Prometheus sets it)", set: str(func(c *Config) *string { return &c.Instance })},
	{flag: "service", env: "MG_SERVICE", usage: "service label added to all metrics (default none)", set: str(func(c *Config) *string { return &c.Service })},
	{flag: "env", env: "MG_ENV", usage: "env label added to all metrics (default none)", set: str(func(c *Config) *string { return &c.Env })},
	{flag: "prometheus-url", env: "MG_PROMETHEUS_URL", usage: "Prometheus URL for query links in the UI (default http://localhost:9090)", set: str(func(c *Config) *string { return &c.PrometheusURL })},
	{flag: "seasonality-period", env: "MG_SEASONALITY_PERIOD", usage: "period of the seasonality sine wave (default 1h)", set: dur(func(c *Config) *time.Duration { return &c.SeasonalityPeriod })},
	{flag: "go-collector", env: "MG_GO_COLLECTOR", usage: "also export Go runtime and process metrics", bool: true, set: func(c *Config, v string) error {
		b, err := strconv.ParseBool(v)
		c.GoCollector = b
		return err
	}},
}

// Load reads the configuration from args (without the program name), the
// environment and the config file named by --config or MG_CONFIG.
func Load(args []string, getenv func(string) string, stderr io.Writer) (Config, error) {
	fs := flag.NewFlagSet("metrics-generator", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var configPath string
	var showVersion bool
	fs.StringVar(&configPath, "config", "", "YAML config file (env MG_CONFIG)")
	fs.BoolVar(&showVersion, "version", false, "print the version and exit")
	flagValues := map[string]string{}
	for _, s := range settings {
		name := s.flag
		usage := fmt.Sprintf("%s (env %s)", s.usage, s.env)
		if s.bool {
			fs.BoolFunc(name, usage, func(v string) error { flagValues[name] = v; return nil })
		} else {
			fs.Func(name, usage, func(v string) error { flagValues[name] = v; return nil })
		}
	}
	if err := fs.Parse(args); err != nil {
		return Config{}, err
	}
	if fs.NArg() > 0 {
		return Config{}, fmt.Errorf("unexpected arguments: %v", fs.Args())
	}

	c := Defaults()
	c.ShowVersion = showVersion
	if configPath == "" {
		configPath = getenv("MG_CONFIG")
	}
	if configPath != "" {
		data, err := os.ReadFile(configPath)
		if err != nil {
			return Config{}, err
		}
		if err := Parse(data, &c); err != nil {
			return Config{}, fmt.Errorf("%s: %w", configPath, err)
		}
	}
	for _, s := range settings {
		if v := getenv(s.env); v != "" {
			if err := s.set(&c, v); err != nil {
				return Config{}, fmt.Errorf("%s: %w", s.env, err)
			}
		}
	}
	for _, s := range settings {
		if v, ok := flagValues[s.flag]; ok {
			if err := s.set(&c, v); err != nil {
				return Config{}, fmt.Errorf("--%s: %w", s.flag, err)
			}
		}
	}
	return c, c.Validate()
}

// Parse decodes YAML into c. Fields set in the YAML replace the values in c
// (lists and maps as a whole), other fields keep their values. Unknown
// fields are an error.
func Parse(data []byte, c *Config) error {
	var f Config
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(&f); err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	if f.Listen != "" {
		c.Listen = f.Listen
	}
	if f.Tick != 0 {
		c.Tick = f.Tick
	}
	if f.Instance != "" {
		c.Instance = f.Instance
	}
	if f.Service != "" {
		c.Service = f.Service
	}
	if f.Env != "" {
		c.Env = f.Env
	}
	if f.PrometheusURL != "" {
		c.PrometheusURL = f.PrometheusURL
	}
	if f.GoCollector {
		c.GoCollector = true
	}
	if f.SeasonalityPeriod != 0 {
		c.SeasonalityPeriod = f.SeasonalityPeriod
	}
	if f.Methods != nil {
		c.Methods = f.Methods
	}
	if f.Paths != nil {
		c.Paths = f.Paths
	}
	if f.HistogramBuckets != nil {
		c.HistogramBuckets = f.HistogramBuckets
	}
	if f.DiskSizeBytes != 0 {
		c.DiskSizeBytes = f.DiskSizeBytes
	}
	if f.Knobs != nil {
		c.Knobs = f.Knobs
	}
	if f.Presets != nil {
		c.Presets = f.Presets
	}
	return nil
}

func (c Config) Validate() error {
	switch {
	case c.Tick <= 0:
		return fmt.Errorf("tick must be positive")
	case c.SeasonalityPeriod <= 0:
		return fmt.Errorf("seasonality_period must be positive")
	case len(c.Paths) == 0:
		return fmt.Errorf("at least one path is needed")
	case len(c.Methods) == 0:
		return fmt.Errorf("at least one method is needed")
	case c.DiskSizeBytes <= 0:
		return fmt.Errorf("disk_size_bytes must be positive")
	case len(c.HistogramBuckets) == 0 || !slices.IsSorted(c.HistogramBuckets):
		return fmt.Errorf("histogram_buckets must be a non-empty ascending list")
	}
	return nil
}
