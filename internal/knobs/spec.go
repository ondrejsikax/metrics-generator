// Package knobs holds the manually controlled values that drive the simulation.
package knobs

const (
	RequestRate          = "request_rate"
	ErrorRate            = "error_rate"
	LatencyMedian        = "latency_median"
	LatencySpread        = "latency_spread"
	SeasonalityAmplitude = "seasonality_amplitude"
	Noise                = "noise"
	MemoryBytes          = "memory_bytes"
	MemorySlope          = "memory_slope"
	DiskFreeBytes        = "disk_free_bytes"
	DiskSlope            = "disk_slope"
	QueueConsumerSpeed   = "queue_consumer_speed"
	TargetDown           = "target_down"
	HighCardinality      = "high_cardinality"
)

// Values of the target_down knob.
const (
	TargetUp   = 0
	Target500  = 1
	TargetHang = 2
)

const (
	MiB = 1 << 20
	GiB = 1 << 30
)

// Spec describes a knob: its range, how the UI shows it and whether it can be
// overridden per path. Values are always in base units (seconds, bytes);
// the UI shows value / Factor in Unit.
type Spec struct {
	Name      string   `json:"name"`
	Label     string   `json:"label"`
	Group     string   `json:"group"`
	Help      string   `json:"help"`
	Unit      string   `json:"unit"`
	Factor    float64  `json:"factor"`
	Min       float64  `json:"min"`
	Max       float64  `json:"max"`
	SliderMin float64  `json:"slider_min"`
	SliderMax float64  `json:"slider_max"`
	Step      float64  `json:"step"`
	Scale     string   `json:"scale"`             // linear or log
	Options   []string `json:"options,omitempty"` // select knobs: value is the option index
	PerPath   bool     `json:"per_path"`
	Default   float64  `json:"default"`
}

// Group is a set of knobs shown together, with PromQL queries that show their effect.
type Group struct {
	Name    string  `json:"name"`
	Title   string  `json:"title"`
	Queries []Query `json:"queries"`
}

type Query struct {
	Title string `json:"title"`
	Expr  string `json:"expr"`
}

var Groups = []Group{
	{
		Name:  "traffic",
		Title: "Traffic",
		Queries: []Query{
			{Title: "Requests per second", Expr: `sum(rate(http_requests_total[1m]))`},
			{Title: "Requests per second by path", Expr: `sum by (path) (rate(http_requests_total[1m]))`},
			{Title: "rate vs irate", Expr: `sum(irate(http_requests_total[1m]))`},
			{Title: "Compared to 1h ago", Expr: `sum(rate(http_requests_total[5m])) / sum(rate(http_requests_total[5m] offset 1h))`},
			{Title: "Top 3 paths", Expr: `topk(3, sum by (path) (rate(http_requests_total[5m])))`},
		},
	},
	{
		Name:  "errors",
		Title: "Errors",
		Queries: []Query{
			{Title: "Error ratio", Expr: `sum(rate(http_requests_total{status_code=~"5.."}[5m])) / sum(rate(http_requests_total[5m]))`},
			{Title: "Errors per second by status code", Expr: `sum by (status_code) (rate(http_requests_total{status_code=~"5.."}[1m]))`},
			{Title: "Error ratio by path", Expr: `sum by (path) (rate(http_requests_total{status_code=~"5.."}[5m])) / sum by (path) (rate(http_requests_total[5m]))`},
		},
	},
	{
		Name:  "latency",
		Title: "Latency",
		Queries: []Query{
			{Title: "p99 latency", Expr: `histogram_quantile(0.99, sum by (le) (rate(http_request_duration_seconds_bucket[5m])))`},
			{Title: "p50 / p99 by path", Expr: `histogram_quantile(0.5, sum by (path, le) (rate(http_request_duration_seconds_bucket[5m])))`},
			{Title: "Average latency", Expr: `sum(rate(http_request_duration_seconds_sum[5m])) / sum(rate(http_request_duration_seconds_count[5m]))`},
			{Title: "Share of requests under 250ms (Apdex-like)", Expr: `sum(rate(http_request_duration_seconds_bucket{le="0.25"}[5m])) / sum(rate(http_request_duration_seconds_count[5m]))`},
			{Title: "Summary quantile (cannot be aggregated)", Expr: `http_request_duration_summary_seconds{quantile="0.99"}`},
		},
	},
	{
		Name:  "resources",
		Title: "Resources",
		Queries: []Query{
			{Title: "Memory growth per second", Expr: `deriv(process_memory_bytes[10m])`},
			{Title: "Memory in 1h (prediction)", Expr: `predict_linear(process_memory_bytes[15m], 3600)`},
			{Title: "Disk full within 4h", Expr: `predict_linear(disk_free_bytes[30m], 4 * 3600) < 0`},
			{Title: "Disk free %", Expr: `100 * disk_free_bytes / disk_size_bytes`},
			{Title: "Queue depth", Expr: `max_over_time(queue_depth[5m])`},
			{Title: "In-flight requests", Expr: `sum by (path) (http_requests_in_flight)`},
		},
	},
	{
		Name:  "target",
		Title: "Target & series",
		Queries: []Query{
			{Title: "Targets up", Expr: `up`},
			{Title: "Metric is missing", Expr: `absent(http_requests_total)`},
			{Title: "Counter resets in the last 15m", Expr: `resets(http_requests_total[15m])`},
			{Title: "Number of series per metric", Expr: `topk(10, count by (__name__) ({__name__=~".+"}))`},
			{Title: "Series of http_requests_total", Expr: `count(http_requests_total)`},
			{Title: "Paths that disappeared", Expr: `absent_over_time(http_requests_total{path="/api/products"}[5m])`},
			{Title: "Join with build info", Expr: `sum by (instance) (rate(http_requests_total[5m])) * on (instance) group_left (version) app_build_info`},
		},
	},
}

// DefaultSpecs returns the knob specifications. diskSize sets the range of the disk knob.
func DefaultSpecs(diskSize float64) []Spec {
	specs := []Spec{
		{Name: RequestRate, Label: "Request rate", Group: "traffic", Unit: "req/s", Factor: 1, Min: 0, Max: 10000, SliderMax: 1000, Step: 1, Scale: "linear", PerPath: true, Default: 50,
			Help: "Total requests per second, split evenly across paths. A per-path override sets that path's rate."},
		{Name: SeasonalityAmplitude, Label: "Seasonality", Group: "traffic", Unit: "×", Factor: 1, Min: 0, Max: 1, SliderMax: 1, Step: 0.05, Scale: "linear", Default: 0.3,
			Help: "Amplitude of the sine wave that modulates the request rate. 0 = flat."},
		{Name: Noise, Label: "Noise", Group: "traffic", Unit: "×", Factor: 1, Min: 0, Max: 1, SliderMax: 1, Step: 0.05, Scale: "linear", Default: 0.1,
			Help: "Random jitter on rates, latency and gauges."},
		{Name: ErrorRate, Label: "Error rate", Group: "errors", Unit: "%", Factor: 1, Min: 0, Max: 100, SliderMax: 100, Step: 0.5, Scale: "linear", PerPath: true, Default: 1,
			Help: "Share of requests that return 5xx."},
		{Name: LatencyMedian, Label: "Latency median", Group: "latency", Unit: "ms", Factor: 0.001, Min: 0.001, Max: 30, SliderMax: 10, Step: 1, Scale: "log", PerPath: true, Default: 0.05,
			Help: "Median request duration (log-normal distribution)."},
		{Name: LatencySpread, Label: "Latency spread", Group: "latency", Unit: "σ", Factor: 1, Min: 0, Max: 3, SliderMax: 2, Step: 0.05, Scale: "linear", PerPath: true, Default: 0.5,
			Help: "Width of the latency distribution. Higher = longer tail, bigger gap between p50 and p99."},
		{Name: MemoryBytes, Label: "Memory", Group: "resources", Unit: "MiB", Factor: MiB, Min: 0, Max: 64 * GiB, SliderMax: 8 * GiB, Step: 1, Scale: "linear", Default: 256 * MiB,
			Help: "Current process_memory_bytes. Changes by itself when the growth is not 0."},
		{Name: MemorySlope, Label: "Memory growth", Group: "resources", Unit: "MiB/s", Factor: MiB, Min: -1024 * MiB, Max: 1024 * MiB, SliderMin: -1 * MiB, SliderMax: 10 * MiB, Step: 0.1, Scale: "linear", Default: 0,
			Help: "Memory change per second. Positive = leak."},
		{Name: DiskFreeBytes, Label: "Disk free", Group: "resources", Unit: "GiB", Factor: GiB, Min: 0, Max: diskSize, SliderMax: diskSize, Step: 0.1, Scale: "linear", Default: diskSize * 0.8,
			Help: "Current disk_free_bytes. Changes by itself when the drain is not 0."},
		{Name: DiskSlope, Label: "Disk drain", Group: "resources", Unit: "MiB/s", Factor: MiB, Min: -10 * GiB, Max: 10 * GiB, SliderMin: -10 * MiB, SliderMax: 100 * MiB, Step: 1, Scale: "linear", Default: 0,
			Help: "Disk space consumed per second. Positive = disk filling up."},
		{Name: QueueConsumerSpeed, Label: "Queue consumer speed", Group: "resources", Unit: "× baseline", Factor: 1, Min: 0, Max: 10, SliderMax: 3, Step: 0.05, Scale: "linear", Default: 1.5,
			Help: "Consumer capacity relative to the job inflow at the default request rate. Below 1 the queue grows; traffic spikes can also outrun it."},
		{Name: TargetDown, Label: "Target down", Group: "target", Unit: "", Factor: 1, Min: 0, Max: 2, SliderMax: 2, Step: 1, Scale: "linear", Options: []string{"off", "500", "hang"}, Default: TargetUp,
			Help: "Makes /metrics fail with HTTP 500 or hang past the scrape timeout."},
		{Name: HighCardinality, Label: "High-cardinality label", Group: "target", Unit: "user_id values", Factor: 1, Min: 0, Max: 100000, SliderMax: 5000, Step: 1, Scale: "linear", Default: 0,
			Help: "Adds a user_id label to http_requests_total with this many values. 0 = off."},
	}
	for i := range specs {
		if specs[i].SliderMin == 0 {
			specs[i].SliderMin = specs[i].Min
		}
	}
	return specs
}
