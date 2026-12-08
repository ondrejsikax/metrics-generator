# plan v3

**metrics-generator** is a tool for Prometheus training that generates realistic metrics you control by hand. It exposes `/metrics` for Prometheus scraping, a web UI with knobs to change the metrics live, and a REST API with the same controls.

Goal: let a trainer turn knobs (more traffic, more errors, slower responses, a leak, an outage, ...) and have students detect and explain the change with PromQL, alerts and dashboards.

## Non-goals

- No persistence: state lives in memory, a restart resets it (which is itself a knob).
- No authentication.
- Not a load generator or benchmark tool.

## Metrics

Names follow Prometheus conventions (base units, `_total` suffix on counters).

| Metric | Type | Labels | Teaches |
|---|---|---|---|
| `http_requests_total` | Counter | `method`, `path`, `status_code` | `rate`, `sum by`, `topk`, error ratio |
| `http_request_duration_seconds` | Histogram | `method`, `path` | `histogram_quantile`, SLOs, Apdex |
| `http_request_duration_summary_seconds` | Summary | `method`, `path` | Why summary quantiles cannot be aggregated |
| `http_requests_in_flight` | Gauge | `path` | Saturation, `max_over_time` |
| `queue_depth` | Gauge | `queue` | Saturation alerts |
| `process_memory_bytes` | Gauge | none | `predict_linear`, `deriv` |
| `disk_free_bytes`, `disk_size_bytes` | Gauge | `device` | `predict_linear` disk-full alerts, free % |
| `app_build_info` | Gauge (always 1) | `version`, `commit` | `group_left` joins |

Every series also gets the target labels `instance`, `service` and `env` from the scrape config or from flags.

Notes:

- Error rate is derived as `rate(http_requests_total{status_code=~"5.."}[5m]) / rate(http_requests_total[5m])`. There is no separate errors counter.
- Throughput is derived as `rate(http_requests_total[5m])`. There is no throughput gauge (a classic anti-pattern).
- Histogram buckets are configurable. The defaults suit a web API: 5ms to 10s.
- The Go runtime and process collectors are optional (`--go-collector`), off by default to keep `/metrics` readable for beginners.
- Optional: native histograms, and exemplars on the histogram.

## Knobs

Knobs are the core of the tool: the simulation is driven only by the current knob values. The simulation ticks every second and turns the knobs into metric updates.

| Knob | UI control | Drives | Teaches |
|---|---|---|---|
| Request rate (req/s) | Slider | `http_requests_total`, `http_requests_in_flight` | `rate` vs `irate`, choosing the range window |
| Error rate (% 5xx) | Slider | `status_code` distribution | Error ratio, alert `for:` |
| Latency median | Slider | Histogram and summary observations | `histogram_quantile`, SLO burn rate |
| Latency spread (tail) | Slider | Histogram and summary observations | p50 vs p99, tail latency |
| Seasonality amplitude | Slider (0 = flat) | Sine modulation of the request rate, default period 1h | `avg_over_time`, `offset` |
| Noise | Slider | Random jitter on all rates | Smoothing, range windows |
| Memory | Value + growth slope (bytes/s) | `process_memory_bytes` | `predict_linear`, `deriv` |
| Disk free | Value + drain slope (bytes/s) | `disk_free_bytes` | `predict_linear` disk-full alerts |
| Queue consumer speed | Slider (vs. request rate) | `queue_depth` | Saturation, gauge alerts |
| Target down | Toggle: off / 500 / hang | `/metrics` behaviour | `up`, `absent()`, scrape timeouts |
| Restart | Button | Resets all counters to 0 | How `rate()` handles resets, `resets()` |
| Paths | Add / remove | Series appear and disappear | Staleness, `absent_over_time` |
| High-cardinality label | Toggle + number of values | Adds `user_id` to `http_requests_total` | Cardinality debugging, `count by` |

Rules:

- **Counters and histograms are never set directly.** Knobs control their rate and distribution, and the generator increments them, so the data is always valid: counters are monotonic except after Restart.
- **Gauges** can be set to a value or given a slope (growth per second).
- **Scope**: knobs are global. Request rate, error rate and latency can be overridden per `path`, for example to make one endpoint slow.
- Changes apply on the next tick. Optionally, a change can ramp to the new value over a duration instead of jumping.
- Defaults come from the configuration. "Reset knobs" returns to them.

## Presets (scenarios)

Presets are optional shortcuts that move knobs, possibly over time. Each preset carries metadata: a description, suggested PromQL queries and an example alert rule.

| Preset | Knob changes |
|---|---|
| `traffic-spike` | Request rate ×N for a duration, then back |
| `latency-degradation` | Latency median and spread up, optionally on one path |
| `error-burst` | Error rate to X % for a duration |
| `flapping` | Error rate toggles on and off every N seconds |
| `memory-leak` | Memory growth slope > 0 |
| `disk-filling` | Disk drain slope > 0 |
| `outage` | Target down for a duration |
| `series-churn` | Removes a path and adds a new one |
| `cardinality-explosion` | High-cardinality label on |
| `queue-backlog` | Queue consumer speed below the request rate |

- Presets can run together, for example `traffic-spike` with `latency-degradation`.
- A preset with a duration restores the knobs it changed when it ends.
- **Manual wins**: if you move a knob while a preset is running, the preset stops controlling that knob and leaves your value in place.

## Interfaces

### HTTP endpoints

- `GET /metrics`: Prometheus exposition.
- `GET /`: web UI.
- `GET /api/knobs`: current knob values, including per-path overrides.
- `PATCH /api/knobs`: change one or more knobs, optional `{ "ramp": "30s" }`.
- `POST /api/knobs/reset`: back to the configured defaults.
- `POST /api/restart`: reset counters.
- `GET /api/presets`: list presets with their metadata and state.
- `POST /api/presets/{name}/start`: body `{ "duration": "5m", "params": {...} }`.
- `POST /api/presets/{name}/stop`.
- `GET /api/state`: current derived values (rates, error ratio, quantiles) for the UI charts.
- `GET /healthz`, `GET /version`.

The UI is only a client of the API, so trainers can script a session with `curl`.

### Configuration

Precedence: flags, then environment variables (`MG_*`), then a YAML config file (`--config`), then built-in defaults.

The config covers: listen address (default `:8000`), tick interval, label values (methods, paths, status codes), default knob values, histogram buckets, seasonality period (default 1h, so a training session shows a full cycle) and preset defaults.

### UI

- Server-rendered `html/template`, embedded with `go:embed`. No JS build step.
- Vendored, embedded libraries: [uPlot](https://github.com/leeoniya/uPlot) for charts and optionally [htmx](https://htmx.org) for interactions.
- **Knob panel**: sliders, toggles and buttons for every knob, grouped by area (traffic, errors, latency, resources, target). Per-path overrides in an expandable section. A "Reset knobs" button.
- **Live charts** next to the knobs: request rate, error ratio, p50/p95/p99 latency, in-flight requests, memory, disk and queue. Moving a knob shows its effect immediately.
- **Presets panel**: start and stop buttons, a duration and the parameters, and an indicator of which knobs a running preset controls.
- Each knob group and preset shows PromQL queries for students to copy, with a link that opens them in Prometheus (`--prometheus-url`).

## Multi-instance

Most useful exercises need several targets.

- Flags and environment variables: `--instance`, `--service`, `--env`.
- `training/docker-compose.yml` runs 3 replicas of the same service, plus one replica of a second service.
- Each replica has its own knobs, so the trainer can break one replica on purpose.

## Implementation

- Go, single static binary, module `github.com/ondrejsikax/metrics-generator`.
- `github.com/prometheus/client_golang` for the metrics.
- Package layout: `cmd/`, `internal/knobs` (knob state, ramps, ownership by presets), `internal/sim` (tick loop that turns knobs into metrics), `internal/preset`, `internal/api`, `internal/ui` (templates and static files).
- Unit tests: counter monotonicity, restart behaviour, ramps, preset expiry and the "manual wins" rule.
- Dockerfile with a multi-stage build and a distroless or scratch final image; multi-arch images (amd64, arm64).
- goreleaser for binaries and images, GitHub Actions for CI.

## Training kit (`training/`)

- `docker-compose.yml`: several generator replicas, Prometheus, Alertmanager and Grafana.
- `prometheus.yml` with prewired scrape configs and target labels.
- `rules/`: example recording rules and alert rules, one per knob area.
- A Grafana dashboard JSON (RED method and saturation).
- `EXERCISES.md`: exercises with hidden solutions.

## Milestones

1. **MVP**: the HTTP metrics (counter, histogram, in-flight gauge); the knobs for request rate, error rate, latency, seasonality, target down and restart; the knob API; a UI with knobs and live charts; a Dockerfile and the compose stack.
2. **More knobs**: memory, disk, queue, paths, the high-cardinality label, per-path overrides, ramps. Add the summary and the info metric.
3. **Presets and training content**: presets with PromQL hints, alert rules, the Grafana dashboard, `EXERCISES.md`.
4. **Extras**: native histograms, exemplars, goreleaser releases.
