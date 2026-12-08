// Package sim turns the knob values into Prometheus metrics, one tick at a time.
package sim

import (
	"fmt"
	"math"
	"math/rand/v2"
	"slices"
	"sort"
	"sync"
	"time"

	"github.com/ondrejsikax/metrics-generator/internal/knobs"
	"github.com/prometheus/client_golang/prometheus"
)

// Share of requests that enqueue a background job.
const jobsPerRequest = 0.1

type Options struct {
	Methods           map[string]float64 // method -> weight
	Buckets           []float64
	SeasonalityPeriod time.Duration
	DiskSize          float64
	Version, Commit   string
	HistorySize       int    // number of ticks kept for the UI charts
	Seed              uint64 // 0 = random
}

// Point is one tick as seen by the UI charts.
type Point struct {
	T           int64    `json:"t"` // unix milliseconds
	RequestRate float64  `json:"request_rate"`
	ErrorRatio  float64  `json:"error_ratio"`
	P50         *float64 `json:"p50"`
	P95         *float64 `json:"p95"`
	P99         *float64 `json:"p99"`
	InFlight    float64  `json:"in_flight"`
	Memory      float64  `json:"memory"`
	DiskFree    float64  `json:"disk_free"`
	Queue       float64  `json:"queue"`
	Up          int      `json:"up"`
}

type Sim struct {
	mu      sync.Mutex
	knobs   *knobs.State
	opts    Options
	rng     *rand.Rand
	start   time.Time
	methods []string
	mcum    []float64 // cumulative method weights

	requests     *prometheus.CounterVec
	requestsUser *prometheus.CounterVec
	duration     *prometheus.HistogramVec
	summary      *prometheus.SummaryVec
	inFlight     *prometheus.GaugeVec
	queue        *prometheus.GaugeVec
	memory       prometheus.Gauge
	diskFree     *prometheus.GaugeVec
	diskSize     *prometheus.GaugeVec
	buildInfo    *prometheus.GaugeVec

	queueDepth float64
	paths      []string
	highCard   int
	history    []Point
}

func New(k *knobs.State, opts Options, start time.Time) (*Sim, error) {
	if len(opts.Methods) == 0 {
		return nil, fmt.Errorf("at least one method is needed")
	}
	if opts.SeasonalityPeriod <= 0 {
		return nil, fmt.Errorf("seasonality period must be positive")
	}
	if opts.HistorySize <= 0 {
		opts.HistorySize = 900
	}
	seed := opts.Seed
	if seed == 0 {
		seed = rand.Uint64()
	}
	s := &Sim{
		knobs: k,
		opts:  opts,
		rng:   rand.New(rand.NewPCG(seed, seed^0x9e3779b97f4a7c15)),
		start: start,
	}
	for m := range opts.Methods {
		s.methods = append(s.methods, m)
	}
	sort.Strings(s.methods)
	total := 0.0
	for _, m := range s.methods {
		w := opts.Methods[m]
		if w < 0 {
			return nil, fmt.Errorf("method %s: weight must not be negative", m)
		}
		total += w
		s.mcum = append(s.mcum, total)
	}
	if total <= 0 {
		return nil, fmt.Errorf("method weights must add up to more than 0")
	}

	s.requests = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "http_requests_total", Help: "Total number of HTTP requests.",
	}, []string{"method", "path", "status_code"})
	s.requestsUser = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "http_requests_total", Help: "Total number of HTTP requests.",
	}, []string{"method", "path", "status_code", "user_id"})
	s.duration = prometheus.NewHistogramVec(prometheus.HistogramOpts{
		Name: "http_request_duration_seconds", Help: "HTTP request duration in seconds.", Buckets: opts.Buckets,
	}, []string{"method", "path"})
	s.summary = prometheus.NewSummaryVec(prometheus.SummaryOpts{
		Name:       "http_request_duration_summary_seconds",
		Help:       "HTTP request duration in seconds, as a summary (quantiles per instance, cannot be aggregated).",
		Objectives: map[float64]float64{0.5: 0.05, 0.9: 0.01, 0.99: 0.001},
		MaxAge:     time.Minute,
	}, []string{"method", "path"})
	s.inFlight = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Name: "http_requests_in_flight", Help: "Number of HTTP requests being served.",
	}, []string{"path"})
	s.queue = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Name: "queue_depth", Help: "Number of jobs waiting in the queue.",
	}, []string{"queue"})
	s.memory = prometheus.NewGauge(prometheus.GaugeOpts{
		Name: "process_memory_bytes", Help: "Memory used by the process in bytes.",
	})
	s.diskFree = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Name: "disk_free_bytes", Help: "Free disk space in bytes.",
	}, []string{"device"})
	s.diskSize = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Name: "disk_size_bytes", Help: "Disk size in bytes.",
	}, []string{"device"})
	s.buildInfo = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Name: "app_build_info", Help: "Build information, always 1.",
	}, []string{"version", "commit"})

	s.buildInfo.WithLabelValues(opts.Version, opts.Commit).Set(1)
	s.diskSize.WithLabelValues("sda1").Set(opts.DiskSize)
	s.paths = k.Paths()
	s.refreshGauges()
	return s, nil
}

// Describe sends nothing: the collector is unchecked, because
// http_requests_total switches between two label sets.
func (s *Sim) Describe(chan<- *prometheus.Desc) {}

func (s *Sim) Collect(ch chan<- prometheus.Metric) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.highCard > 0 {
		s.requestsUser.Collect(ch)
	} else {
		s.requests.Collect(ch)
	}
	s.duration.Collect(ch)
	s.summary.Collect(ch)
	s.inFlight.Collect(ch)
	s.queue.Collect(ch)
	s.memory.Collect(ch)
	s.diskFree.Collect(ch)
	s.diskSize.Collect(ch)
	s.buildInfo.Collect(ch)
}

// Restart simulates a process restart: all counters, histograms and summaries
// start from zero, the queue is lost and memory drops back to its default.
func (s *Sim) Restart() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.requests.Reset()
	s.requestsUser.Reset()
	s.duration.Reset()
	s.summary.Reset()
	s.queueDepth = 0
	def := s.knobs.Default(knobs.MemoryBytes)
	_ = s.knobs.Apply([]knobs.Change{{Key: knobs.Key{Name: knobs.MemoryBytes}, Value: &def}}, 0)
	s.refreshGauges()
}

func (s *Sim) refreshGauges() {
	noise := s.knobs.Value(knobs.Noise)
	s.memory.Set(math.Max(0, s.knobs.Value(knobs.MemoryBytes)*(1+noise*0.01*s.rng.NormFloat64())))
	s.diskFree.WithLabelValues("sda1").Set(s.knobs.Value(knobs.DiskFreeBytes))
	s.queue.WithLabelValues("jobs").Set(math.Round(s.queueDepth))
}

// Step simulates dt seconds of traffic ending at now.
func (s *Sim) Step(now time.Time, dt float64) {
	snap := s.knobs.Snapshot()
	eff := func(name, path string) float64 {
		if v, ok := snap.Overrides[path][name]; ok {
			return v
		}
		return snap.Values[name]
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	// Paths that disappeared stop exporting their series.
	for _, p := range s.paths {
		if !slices.Contains(snap.Paths, p) {
			l := prometheus.Labels{"path": p}
			s.requests.DeletePartialMatch(l)
			s.requestsUser.DeletePartialMatch(l)
			s.duration.DeletePartialMatch(l)
			s.summary.DeletePartialMatch(l)
			s.inFlight.DeletePartialMatch(l)
		}
	}
	s.paths = slices.Clone(snap.Paths)

	hc := int(snap.Values[knobs.HighCardinality])
	if hc < s.highCard {
		s.requestsUser.Reset() // drop user_id values that no longer exist
	}
	s.highCard = hc

	noise := snap.Values[knobs.Noise]
	phase := 2 * math.Pi * now.Sub(s.start).Seconds() / s.opts.SeasonalityPeriod.Seconds()
	seasonal := 1 + snap.Values[knobs.SeasonalityAmplitude]*math.Sin(phase)

	type series struct{ method, path, code, user string }
	counts := map[series]float64{}
	var latencies []float64
	total, errors, inFlightSum := 0.0, 0.0, 0.0

	for _, path := range snap.Paths {
		rate := snap.Values[knobs.RequestRate] / float64(len(snap.Paths))
		if v, ok := snap.Overrides[path][knobs.RequestRate]; ok {
			rate = v
		}
		rate = math.Max(0, rate*seasonal*(1+noise*0.3*s.rng.NormFloat64()))
		errRate := eff(knobs.ErrorRate, path) / 100
		median := eff(knobs.LatencyMedian, path) * math.Max(0.1, 1+noise*0.2*s.rng.NormFloat64())
		spread := eff(knobs.LatencySpread, path)

		n := s.poisson(rate * dt)
		for range n {
			method := s.method()
			code := s.status(method, errRate)
			lat := math.Exp(math.Log(median) + spread*s.rng.NormFloat64())
			s.duration.WithLabelValues(method, path).Observe(lat)
			s.summary.WithLabelValues(method, path).Observe(lat)
			latencies = append(latencies, lat)
			counts[series{method, path, code, ""}]++
			if hc > 0 {
				counts[series{method, path, code, fmt.Sprintf("user-%05d", s.rng.IntN(hc))}]++
			}
			if code[0] == '5' {
				errors++
			}
		}
		total += float64(n)

		// Little's law: requests in flight = arrival rate × mean duration.
		mean := median * math.Exp(spread*spread/2)
		inFlight := math.Round(math.Max(0, rate*mean*(1+noise*0.2*s.rng.NormFloat64())))
		s.inFlight.WithLabelValues(path).Set(inFlight)
		inFlightSum += inFlight
	}
	for k, c := range counts {
		if k.user == "" {
			s.requests.WithLabelValues(k.method, k.path, k.code).Add(c)
		} else {
			s.requestsUser.WithLabelValues(k.method, k.path, k.code, k.user).Add(c)
		}
	}

	// Jobs come in with the traffic; consumers have a fixed capacity relative
	// to the baseline (default) request rate, so a traffic spike fills the queue.
	inflow := total * jobsPerRequest
	capacity := snap.Values[knobs.QueueConsumerSpeed] * s.knobs.Default(knobs.RequestRate) * jobsPerRequest * dt
	s.queueDepth = min(max(0, s.queueDepth+inflow-capacity), 1e9)
	jitter := 0.0
	if s.queueDepth > 0 || noise > 0 {
		jitter = math.Abs(s.rng.NormFloat64()) * noise * 5
	}
	s.queue.WithLabelValues("jobs").Set(math.Round(s.queueDepth + jitter))
	s.memory.Set(math.Max(0, snap.Values[knobs.MemoryBytes]*(1+noise*0.01*s.rng.NormFloat64())))
	s.diskFree.WithLabelValues("sda1").Set(snap.Values[knobs.DiskFreeBytes])

	p := Point{
		T:           now.UnixMilli(),
		RequestRate: total / dt,
		InFlight:    inFlightSum,
		Memory:      snap.Values[knobs.MemoryBytes],
		DiskFree:    snap.Values[knobs.DiskFreeBytes],
		Queue:       math.Round(s.queueDepth + jitter),
		Up:          1,
	}
	if snap.Values[knobs.TargetDown] != knobs.TargetUp {
		p.Up = 0
	}
	if total > 0 {
		p.ErrorRatio = errors / total
		sort.Float64s(latencies)
		p.P50, p.P95, p.P99 = quantile(latencies, 0.5), quantile(latencies, 0.95), quantile(latencies, 0.99)
	}
	s.history = append(s.history, p)
	if len(s.history) > s.opts.HistorySize {
		s.history = slices.Delete(s.history, 0, len(s.history)-s.opts.HistorySize)
	}
}

// History returns the points newer than since (unix milliseconds).
func (s *Sim) History(since int64) []Point {
	s.mu.Lock()
	defer s.mu.Unlock()
	i := sort.Search(len(s.history), func(i int) bool { return s.history[i].T > since })
	return slices.Clone(s.history[i:])
}

func quantile(sorted []float64, q float64) *float64 {
	v := sorted[min(len(sorted)-1, int(q*float64(len(sorted))))]
	return &v
}

func (s *Sim) method() string {
	x := s.rng.Float64() * s.mcum[len(s.mcum)-1]
	i := sort.SearchFloat64s(s.mcum, x)
	return s.methods[min(i, len(s.methods)-1)]
}

func (s *Sim) status(method string, errRate float64) string {
	if s.rng.Float64() < errRate {
		switch x := s.rng.Float64(); {
		case x < 0.7:
			return "500"
		case x < 0.8:
			return "502"
		default:
			return "503"
		}
	}
	if s.rng.Float64() < 0.02 {
		return "404"
	}
	if method == "POST" {
		return "201"
	}
	return "200"
}

func (s *Sim) poisson(lambda float64) int {
	if lambda <= 0 {
		return 0
	}
	if lambda > 30 {
		return max(0, int(math.Round(lambda+math.Sqrt(lambda)*s.rng.NormFloat64())))
	}
	l, k, p := math.Exp(-lambda), 0, 1.0
	for {
		p *= s.rng.Float64()
		if p <= l {
			return k
		}
		k++
	}
}
