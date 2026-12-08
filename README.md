# metrics-generator

A tool for Prometheus training that generates realistic metrics you control by hand. Turn knobs in the web UI (more traffic, more errors, slower responses, a memory leak, an outage, …) and let students find and explain the change with PromQL, alerts and dashboards.

- `/metrics` for Prometheus to scrape
- A web UI with knobs and live charts
- A REST API with the same controls, so a session can be scripted with `curl`
- Presets (scenarios) that move knobs for you, each with PromQL to try and an example alert
- A training kit: a Docker Compose stack with several replicas, Prometheus, Alertmanager, Grafana, alert rules, a dashboard and [exercises](training/EXERCISES.md)

It is a single Go binary with the UI embedded.

## Quick start

```sh
go run github.com/ondrejsikax/metrics-generator@latest
# or
docker run -p 8000:8000 ghcr.io/ondrejsikax/metrics-generator
```

Open <http://localhost:8000> for the UI and <http://localhost:8000/metrics> for the metrics.

The full training stack (3 × `api`, 1 × `checkout`, Prometheus, Alertmanager, Grafana):

```sh
make training-up    # docker compose -f training/docker-compose.yml up -d --build
```

| What | URL |
|---|---|
| Generator UIs | <http://localhost:8001> … <http://localhost:8004> |
| Prometheus | <http://localhost:9090> |
| Alertmanager | <http://localhost:9093> |
| Grafana (dashboard "metrics-generator") | <http://localhost:3000> |

## Metrics

| Metric | Type | Labels |
|---|---|---|
| `http_requests_total` | Counter | `method`, `path`, `status_code` (+ `user_id` when the high-cardinality knob is on) |
| `http_request_duration_seconds` | Histogram | `method`, `path` |
| `http_request_duration_summary_seconds` | Summary | `method`, `path` |
| `http_requests_in_flight` | Gauge | `path` |
| `queue_depth` | Gauge | `queue` |
| `process_memory_bytes` | Gauge | |
| `disk_free_bytes`, `disk_size_bytes` | Gauge | `device` |
| `app_build_info` | Gauge (always 1) | `version`, `commit` |

With `--instance`, `--service` or `--env` every metric also gets that label. `--go-collector` adds the Go runtime and process metrics.

There is deliberately no errors counter and no throughput gauge: error rate and throughput are derived from `http_requests_total` with `rate()`.

## Knobs

The simulation ticks every second and turns the knob values into metrics.

| Knob | Effect |
|---|---|
| `request_rate` | Total requests per second, split evenly across paths |
| `seasonality_amplitude` | Sine wave on the request rate (period 1h by default) |
| `noise` | Random jitter on rates, latency and gauges |
| `error_rate` | Share of requests that return 5xx, in % |
| `latency_median`, `latency_spread` | Log-normal latency distribution (seconds, σ) |
| `memory_bytes`, `memory_slope` | Memory and its growth per second |
| `disk_free_bytes`, `disk_slope` | Free disk space and how fast it drains |
| `queue_consumer_speed` | Queue consumer capacity relative to the baseline inflow |
| `target_down` | `off`, `500` or `hang` for `/metrics` |
| `high_cardinality` | Number of `user_id` values on `http_requests_total` (0 = off) |

Besides the knobs you can add and remove paths, override `request_rate`, `error_rate` and the latency knobs per path, and restart the process (all counters reset to 0).

Counters and histograms are never set directly: knobs control their rate and distribution, so the data is always valid Prometheus data. A change can ramp to its new value over a duration instead of jumping.

## Presets

`traffic-spike`, `latency-degradation`, `error-burst`, `flapping`, `memory-leak`, `disk-filling`, `outage`, `series-churn`, `cardinality-explosion`, `queue-backlog`.

A preset moves knobs, optionally for a set duration, and restores them when it ends. Presets can run together. **Manual wins:** if you move a knob while a preset controls it, the preset lets go of that knob and leaves your value in place.

## API

```sh
# Read all knobs, their specs and which preset controls what
curl localhost:8000/api/knobs

# Change knobs (values in base units; select knobs also take option names)
curl -X PATCH localhost:8000/api/knobs -d '{"values": {"request_rate": 200, "error_rate": 5}, "ramp": "30s"}'
curl -X PATCH localhost:8000/api/knobs -d '{"values": {"target_down": "hang"}}'

# Per-path override (null removes it) and paths
curl -X PATCH localhost:8000/api/knobs -d '{"overrides": {"/api/orders": {"latency_median": 1.5}}}'
curl -X PATCH localhost:8000/api/knobs -d '{"paths": ["/api/users", "/api/orders", "/api/v2/search"]}'

# Back to defaults (also stops all presets), restart the process
curl -X POST localhost:8000/api/knobs/reset
curl -X POST localhost:8000/api/restart

# Presets
curl localhost:8000/api/presets
curl -X POST localhost:8000/api/presets/traffic-spike/start -d '{"duration": "5m", "params": {"factor": 3}}'
curl -X POST localhost:8000/api/presets/traffic-spike/stop

# What the UI charts show
curl 'localhost:8000/api/state?since=0'
```

Also: `GET /healthz`, `GET /version`.

## Configuration

Precedence: flags, then environment variables, then the YAML config file, then defaults.

| Flag | Env | Default |
|---|---|---|
| `--config` | `MG_CONFIG` | |
| `--listen` | `MG_LISTEN` | `:8000` |
| `--tick` | `MG_TICK` | `1s` |
| `--instance`, `--service`, `--env` | `MG_INSTANCE`, `MG_SERVICE`, `MG_ENV` | none |
| `--prometheus-url` | `MG_PROMETHEUS_URL` | `http://localhost:9090` |
| `--seasonality-period` | `MG_SEASONALITY_PERIOD` | `1h` |
| `--go-collector` | `MG_GO_COLLECTOR` | `false` |

Paths, methods, histogram buckets, disk size, default knob values and preset defaults are set in the config file. See [config.example.yaml](config.example.yaml).

## Development

```sh
make test     # go test -race ./...
make lint     # gofmt + go vet
make build    # ./metrics-generator
make docker   # local image
```

Releases are built by goreleaser on `v*` tags (binaries and multi-arch images on ghcr.io).

The UI uses [uPlot](https://github.com/leeoniya/uPlot) (MIT), vendored in `internal/ui/static/vendor`.
