package preset

import (
	"fmt"
	"slices"
	"time"

	"github.com/ondrejsikax/metrics-generator/internal/knobs"
)

var (
	pathParam = Param{Name: "path", Label: "Path", Kind: "path", Default: "", Help: "Only this path; empty = all paths."}
	rampParam = Param{Name: "ramp", Label: "Ramp", Kind: "number", Unit: "s", Min: 0, Max: 3600, Default: 0.0, Help: "Seconds to reach the new value."}
)

func secs(v float64) time.Duration { return time.Duration(v * float64(time.Second)) }

// Defs returns fresh preset definitions.
func Defs() []*Def {
	return []*Def{
		{
			Name: "traffic-spike", Title: "Traffic spike", Timed: true, DefaultDuration: 5 * time.Minute,
			Description: "Multiplies the request rate, then returns to normal.",
			Params: []Param{
				{Name: "factor", Label: "Factor", Kind: "number", Unit: "×", Min: 0, Max: 100, Default: 5.0},
				pathParam, rampParam,
			},
			Knobs: []string{knobs.RequestRate},
			Queries: []knobs.Query{
				{Title: "Requests per second", Expr: `sum(rate(http_requests_total[1m]))`},
				{Title: "rate vs irate", Expr: `sum(irate(http_requests_total[1m]))`},
				{Title: "Compared to 1h ago", Expr: `sum(rate(http_requests_total[5m])) / sum(rate(http_requests_total[5m] offset 1h))`},
			},
			Alert: `- alert: TrafficSpike
  expr: sum(rate(http_requests_total[5m])) > 2 * sum(rate(http_requests_total[1h] offset 10m))
  for: 2m`,
			start: func(r *Run) error {
				k := pathKey(knobs.RequestRate, r.str("path"))
				return r.claim(k, current(r.st, k)*r.num("factor"), secs(r.num("ramp")))
			},
		},
		{
			Name: "latency-degradation", Title: "Latency degradation", Timed: true, DefaultDuration: 10 * time.Minute,
			Description: "Slows requests down and makes the tail longer.",
			Params: []Param{
				{Name: "factor", Label: "Median ×", Kind: "number", Unit: "×", Min: 1, Max: 1000, Default: 10.0},
				{Name: "spread", Label: "Spread +", Kind: "number", Unit: "σ", Min: 0, Max: 3, Default: 0.3},
				pathParam, rampParam,
			},
			Knobs: []string{knobs.LatencyMedian, knobs.LatencySpread},
			Queries: []knobs.Query{
				{Title: "p99 latency", Expr: `histogram_quantile(0.99, sum by (le) (rate(http_request_duration_seconds_bucket[5m])))`},
				{Title: "p99 latency by path", Expr: `histogram_quantile(0.99, sum by (path, le) (rate(http_request_duration_seconds_bucket[5m])))`},
				{Title: "Requests slower than 250ms", Expr: `1 - sum(rate(http_request_duration_seconds_bucket{le="0.25"}[5m])) / sum(rate(http_request_duration_seconds_count[5m]))`},
			},
			Alert: `- alert: HighLatencyP99
  expr: histogram_quantile(0.99, sum by (le) (rate(http_request_duration_seconds_bucket[5m]))) > 1
  for: 5m`,
			start: func(r *Run) error {
				ramp := secs(r.num("ramp"))
				km := pathKey(knobs.LatencyMedian, r.str("path"))
				ks := pathKey(knobs.LatencySpread, r.str("path"))
				if err := r.claim(km, current(r.st, km)*r.num("factor"), ramp); err != nil {
					return err
				}
				return r.claim(ks, current(r.st, ks)+r.num("spread"), ramp)
			},
		},
		{
			Name: "error-burst", Title: "Error burst", Timed: true, DefaultDuration: 5 * time.Minute,
			Description: "Part of the requests fail with 5xx.",
			Params: []Param{
				{Name: "percent", Label: "Errors", Kind: "number", Unit: "%", Min: 0, Max: 100, Default: 20.0},
				pathParam,
			},
			Knobs: []string{knobs.ErrorRate},
			Queries: []knobs.Query{
				{Title: "Error ratio", Expr: `sum(rate(http_requests_total{status_code=~"5.."}[5m])) / sum(rate(http_requests_total[5m]))`},
				{Title: "Error ratio by path", Expr: `sum by (path) (rate(http_requests_total{status_code=~"5.."}[5m])) / sum by (path) (rate(http_requests_total[5m]))`},
			},
			Alert: `- alert: HighErrorRate
  expr: sum(rate(http_requests_total{status_code=~"5.."}[5m])) / sum(rate(http_requests_total[5m])) > 0.05
  for: 2m`,
			start: func(r *Run) error {
				return r.claim(pathKey(knobs.ErrorRate, r.str("path")), r.num("percent"), 0)
			},
		},
		{
			Name: "flapping", Title: "Flapping errors", Timed: true, DefaultDuration: 15 * time.Minute,
			Description: "Errors turn on and off at a fixed interval, to show why alerts need for:.",
			Params: []Param{
				{Name: "percent", Label: "Errors", Kind: "number", Unit: "%", Min: 0, Max: 100, Default: 30.0},
				{Name: "interval", Label: "Interval", Kind: "number", Unit: "s", Min: 1, Max: 3600, Default: 60.0},
			},
			Knobs: []string{knobs.ErrorRate},
			Queries: []knobs.Query{
				{Title: "Error ratio", Expr: `sum(rate(http_requests_total{status_code=~"5.."}[1m])) / sum(rate(http_requests_total[1m]))`},
				{Title: "Smoothed over 10m", Expr: `sum(rate(http_requests_total{status_code=~"5.."}[10m])) / sum(rate(http_requests_total[10m]))`},
				{Title: "Firing alerts", Expr: `ALERTS{alertname="HighErrorRate"}`},
			},
			Alert: `- alert: HighErrorRate
  expr: sum(rate(http_requests_total{status_code=~"5.."}[5m])) / sum(rate(http_requests_total[5m])) > 0.05
  for: 5m  # without for: it fires and resolves with every flap
  keep_firing_for: 5m`,
			start: func(r *Run) error {
				return r.claim(pathKey(knobs.ErrorRate, ""), r.num("percent"), 0)
			},
			tick: func(r *Run, elapsed time.Duration) {
				k := pathKey(knobs.ErrorRate, "")
				on := int(elapsed.Seconds()/r.num("interval"))%2 == 0
				if on {
					r.update(k, r.num("percent"))
				} else {
					r.update(k, r.saved[k])
				}
			},
		},
		{
			Name: "memory-leak", Title: "Memory leak", Timed: true,
			Description: "Memory grows steadily until the preset is stopped. A restart frees the memory, but the leak continues.",
			Params: []Param{
				{Name: "rate", Label: "Growth", Kind: "number", Unit: "MiB/s", Min: 0, Max: 1024, Default: 1.0},
			},
			Knobs: []string{knobs.MemorySlope},
			Queries: []knobs.Query{
				{Title: "Memory", Expr: `process_memory_bytes`},
				{Title: "Growth per second", Expr: `deriv(process_memory_bytes[10m])`},
				{Title: "Memory in 1h", Expr: `predict_linear(process_memory_bytes[15m], 3600)`},
			},
			Alert: `- alert: MemoryLeak
  expr: predict_linear(process_memory_bytes[15m], 3600) > 2 * 1024 * 1024 * 1024
  for: 10m`,
			start: func(r *Run) error {
				return r.claim(pathKey(knobs.MemorySlope, ""), r.num("rate")*knobs.MiB, 0)
			},
		},
		{
			Name: "disk-filling", Title: "Disk filling", Timed: true,
			Description: "Free disk space drops steadily until the preset is stopped.",
			Params: []Param{
				{Name: "rate", Label: "Drain", Kind: "number", Unit: "MiB/s", Min: 0, Max: 10240, Default: 20.0},
			},
			Knobs: []string{knobs.DiskSlope},
			Queries: []knobs.Query{
				{Title: "Disk free %", Expr: `100 * disk_free_bytes / disk_size_bytes`},
				{Title: "Full within 4h", Expr: `predict_linear(disk_free_bytes[30m], 4 * 3600) < 0`},
			},
			Alert: `- alert: DiskWillFillIn4Hours
  expr: predict_linear(disk_free_bytes[30m], 4 * 3600) < 0
  for: 5m`,
			start: func(r *Run) error {
				return r.claim(pathKey(knobs.DiskSlope, ""), r.num("rate")*knobs.MiB, 0)
			},
		},
		{
			Name: "outage", Title: "Outage", Timed: true, DefaultDuration: 2 * time.Minute,
			Description: "The /metrics endpoint fails with HTTP 500 or hangs past the scrape timeout.",
			Params: []Param{
				{Name: "mode", Label: "Mode", Kind: "select", Options: []string{"500", "hang"}, Default: "500"},
			},
			Knobs: []string{knobs.TargetDown},
			Queries: []knobs.Query{
				{Title: "Targets up", Expr: `up`},
				{Title: "Scrape duration", Expr: `scrape_duration_seconds`},
				{Title: "Metric is missing", Expr: `absent(http_requests_total)`},
			},
			Alert: `- alert: TargetDown
  expr: up == 0
  for: 1m`,
			start: func(r *Run) error {
				v := float64(knobs.Target500)
				if r.str("mode") == "hang" {
					v = knobs.TargetHang
				}
				return r.claim(pathKey(knobs.TargetDown, ""), v, 0)
			},
		},
		{
			Name: "series-churn", Title: "Series churn", Timed: false,
			Description: "One path disappears and a new one appears (like a deploy that renames an endpoint). Applies once.",
			Params: []Param{
				{Name: "remove", Label: "Remove", Kind: "path", Default: "", Help: "Path to remove; empty = the last one."},
				{Name: "add", Label: "Add", Kind: "newpath", Default: "/api/v2/products"},
			},
			Knobs: []string{"paths"},
			Queries: []knobs.Query{
				{Title: "Series by path", Expr: `count by (path) (http_requests_total)`},
				{Title: "Path disappeared", Expr: `absent_over_time(http_requests_total{path="/api/products"}[5m])`},
			},
			Alert: `- alert: EndpointGone
  expr: absent_over_time(http_requests_total{path="/api/products"}[5m])
  for: 1m`,
			start: func(r *Run) error {
				paths := r.st.Paths()
				remove, add := r.str("remove"), r.str("add")
				if remove == "" && len(paths) > 0 {
					remove = paths[len(paths)-1]
				}
				paths = slices.DeleteFunc(paths, func(p string) bool { return p == remove })
				if add != "" {
					if slices.Contains(paths, add) {
						return fmt.Errorf("path %q already exists", add)
					}
					paths = append(paths, add)
				}
				if len(paths) == 0 {
					return fmt.Errorf("at least one path must remain")
				}
				return r.st.SetPaths(paths)
			},
		},
		{
			Name: "cardinality-explosion", Title: "Cardinality explosion", Timed: true, DefaultDuration: 10 * time.Minute,
			Description: "Adds a user_id label to http_requests_total, multiplying its number of series.",
			Params: []Param{
				{Name: "values", Label: "user_id values", Kind: "number", Min: 1, Max: 100000, Default: 2000.0},
			},
			Knobs: []string{knobs.HighCardinality},
			Queries: []knobs.Query{
				{Title: "Series of http_requests_total", Expr: `count(http_requests_total)`},
				{Title: "Top metrics by series", Expr: `topk(10, count by (__name__) ({__name__=~".+"}))`},
				{Title: "Samples scraped", Expr: `scrape_samples_scraped`},
			},
			Alert: `- alert: HighCardinality
  expr: count(http_requests_total) > 1000
  for: 5m`,
			start: func(r *Run) error {
				return r.claim(pathKey(knobs.HighCardinality, ""), r.num("values"), 0)
			},
		},
		{
			Name: "queue-backlog", Title: "Queue backlog", Timed: true, DefaultDuration: 10 * time.Minute,
			Description: "Consumers slow down, so jobs pile up in the queue.",
			Params: []Param{
				{Name: "speed", Label: "Consumer speed", Kind: "number", Unit: "× baseline", Min: 0, Max: 10, Default: 0.5},
			},
			Knobs: []string{knobs.QueueConsumerSpeed},
			Queries: []knobs.Query{
				{Title: "Queue depth", Expr: `queue_depth`},
				{Title: "Queue growth per minute", Expr: `deriv(queue_depth[5m]) * 60`},
			},
			Alert: `- alert: QueueBacklog
  expr: queue_depth > 1000 and deriv(queue_depth[10m]) > 0
  for: 10m`,
			start: func(r *Run) error {
				return r.claim(pathKey(knobs.QueueConsumerSpeed, ""), r.num("speed"), 0)
			},
		},
	}
}
