# Exercises

Each exercise has a **trainer** step (what to do in a generator UI or with `curl`) and a **student** task. Solutions are hidden; click to expand.

Start the stack with `make training-up`. Generator UIs: api-1 <http://localhost:8001>, api-2 <http://localhost:8002>, api-3 <http://localhost:8003>, checkout-1 <http://localhost:8004>. Prometheus: <http://localhost:9090>. Grafana: <http://localhost:3000>. Alertmanager: <http://localhost:9093>.

## 1. Request rate

**Student:** How many requests per second does the `api` service handle in total? And per instance?

<details><summary>Solution</summary>

```promql
sum(rate(http_requests_total{service="api"}[1m]))
sum by (instance) (rate(http_requests_total{service="api"}[1m]))
```

A counter only ever grows; `rate()` turns it into a per-second value.
</details>

## 2. rate vs irate

**Trainer:** On api-1 start the **Traffic spike** preset (factor 5, duration 2m).

**Student:** Graph the request rate of api-1 with `rate(...[5m])` and with `irate(...[5m])`. Why do they look different?

<details><summary>Solution</summary>

```promql
sum(rate(http_requests_total{instance="api-1"}[5m]))
sum(irate(http_requests_total{instance="api-1"}[5m]))
```

`rate` averages over the whole 5m window, so the spike ramps up and down slowly. `irate` uses only the last two samples, so it reacts at once but is noisy. Use `rate` for alerts and `irate` for fast-moving graphs.
</details>

## 3. Seasonality and offset

**Student:** Compare the current traffic with the traffic one hour ago (the seasonality period is 1h).

<details><summary>Solution</summary>

```promql
sum(rate(http_requests_total{service="api"}[5m]))
  / sum(rate(http_requests_total{service="api"}[5m] offset 1h))
```

Close to 1 means the same point in the cycle. Needs at least an hour of data.
</details>

## 4. Error ratio

**Trainer:** On api-2 set **Error rate** to 10 %.

**Student:** Which instance has the most errors, as a share of its traffic? Which status codes are returned?

<details><summary>Solution</summary>

```promql
sum by (instance) (rate(http_requests_total{status_code=~"5.."}[5m]))
  / sum by (instance) (rate(http_requests_total[5m]))

sum by (status_code) (rate(http_requests_total{instance="api-2"}[5m]))
```

There is no separate error counter: errors are requests with a 5xx `status_code`.
</details>

## 5. Flapping alerts

**Trainer:** On api-1 start **Flapping errors** (30 %, interval 60s). Then temporarily set `for: 0s` on `HighErrorRate` in `training/rules/alerts.yml` and reload Prometheus (`curl -X POST localhost:9090/-/reload`).

**Student:** Watch the alert at <http://localhost:9090/alerts>. What do `for:` and `keep_firing_for:` change?

<details><summary>Solution</summary>

Without `for:` the alert fires and resolves with every flap, and every change becomes a notification. `for:` requires the condition to hold for a while before firing; `keep_firing_for:` keeps it firing for a while after the condition clears. Both remove the noise.
</details>

## 6. Latency quantiles

**Trainer:** On api-3 start **Latency degradation** for path `/api/orders`.

**Student:** What is the p99 latency of the `api` service, and which path is slow?

<details><summary>Solution</summary>

```promql
histogram_quantile(0.99, sum by (le) (rate(http_request_duration_seconds_bucket{service="api"}[5m])))
histogram_quantile(0.99, sum by (path, le) (rate(http_request_duration_seconds_bucket{service="api"}[5m])))
```

Always keep `le` in the `by` clause: `histogram_quantile` needs the buckets.
</details>

## 7. Histogram vs summary

**Student:** Compute the p99 latency of the whole `api` service once from the histogram and once from the summary `http_request_duration_summary_seconds`. Which one is correct?

<details><summary>Solution</summary>

The histogram can be aggregated: sum the bucket rates across instances, then compute the quantile (exercise 6). A summary's quantiles are computed inside each process. `avg(http_request_duration_summary_seconds{quantile="0.99"})` is **not** the p99 of the service: quantiles cannot be averaged. Summaries are only correct per instance.
</details>

## 8. Target down

**Trainer:** On api-2 set **Target down** to `500`. Later switch it to `hang`.

**Student:** How do you detect that a target is down? What is the difference between the two modes in `scrape_duration_seconds`?

<details><summary>Solution</summary>

```promql
up == 0
scrape_duration_seconds{instance="api-2"}
```

`up` is 0 in both cases. With `500` the scrape fails fast; with `hang` it fails only after `scrape_timeout` (4s), so `scrape_duration_seconds` shows the timeout. While the target is down its other series go stale; `absent(http_requests_total{instance="api-2"})` returns 1.
</details>

## 9. Counter resets

**Trainer:** On api-1 click **Restart process**.

**Student:** Did the request rate drop to zero or go negative? How can you find out that a process restarted?

<details><summary>Solution</summary>

`rate()` detects that a counter went down and treats it as a reset, so the rate stays correct. Find restarts with:

```promql
resets(http_requests_total{instance="api-1"}[15m])
```
</details>

## 10. Memory leak

**Trainer:** On checkout-1 start **Memory leak** (2 MiB/s).

**Student:** How fast is memory growing? When will it reach 2 GiB?

<details><summary>Solution</summary>

```promql
deriv(process_memory_bytes{instance="checkout-1"}[10m])
predict_linear(process_memory_bytes{instance="checkout-1"}[15m], 3600) > 2 * 1024^3
(2 * 1024^3 - process_memory_bytes) / deriv(process_memory_bytes[10m])   # seconds left
```

Use `deriv` for gauges; `rate` is only for counters.
</details>

## 11. Disk filling up

**Trainer:** On api-3 start **Disk filling** (200 MiB/s).

**Student:** Write an alert that fires if the disk will be full within 4 hours.

<details><summary>Solution</summary>

```yaml
- alert: DiskWillFillIn4Hours
  expr: predict_linear(disk_free_bytes[30m], 4 * 3600) < 0
  for: 5m
```
</details>

## 12. Queue backlog and saturation

**Trainer:** On api-1 start **Traffic spike** (factor 3, 10m). The queue consumers have a fixed capacity.

**Student:** Is any queue growing? By how many jobs per minute?

<details><summary>Solution</summary>

```promql
queue_depth > 0
deriv(queue_depth[5m]) * 60
```

The queue grows while the inflow is higher than the consumer capacity, and shrinks only after the spike ends.
</details>

## 13. Series churn

**Trainer:** On api-2 apply **Series churn** (remove `/api/products`, add `/api/v2/products`).

**Student:** Which path disappeared? How long does the old series stay visible?

<details><summary>Solution</summary>

```promql
count by (path) (http_requests_total{instance="api-2"})
absent_over_time(http_requests_total{instance="api-2", path="/api/products"}[5m])
```

A series that disappears from a scrape is marked stale and drops out of instant queries immediately; range queries such as `rate(...[5m])` still see it for the length of the window.
</details>

## 14. Cardinality explosion

**Trainer:** On api-3 start **Cardinality explosion** (2000 values).

**Student:** Which metric has the most series? Which label is responsible?

<details><summary>Solution</summary>

```promql
topk(10, count by (__name__) ({__name__=~".+"}))
count by (instance) (http_requests_total)
count(count by (user_id) (http_requests_total{instance="api-3"}))
```

Also see Status → TSDB Status in Prometheus. Labels with unbounded values (user IDs, request IDs, emails) must never be metric labels.
</details>

## 15. Joins with info metrics

**Student:** Show the request rate per instance together with the version it runs.

<details><summary>Solution</summary>

```promql
sum by (instance) (rate(http_requests_total[5m]))
  * on (instance) group_left (version) app_build_info
```

`app_build_info` is always 1, so multiplying by it only adds the `version` label.
</details>
