# Redis vs no Redis (with Postgres + Grafana) — demo + load test

Direct comparison: 2 Go servers querying the same **real Postgres** data.
One server runs without cache, and one uses Redis as a cache-aside layer in
front of Postgres. k6 load test results are sent to **InfluxDB** and visualized
in **Grafana**, so the difference between both scenarios is visible in graphs,
not only as terminal summary numbers.

```
Without Redis: client -> server -> postgres
With Redis:    client -> server -> redis (hit? return) -> if miss -> postgres -> save to redis
```

## 1. Run all supporting services

```bash
docker compose up -d
```

This starts: Redis, Postgres (auto-seeded with 1000 products), InfluxDB
(stores k6 results), and Grafana (visualization).

Check that all services are ready:
```bash
docker compose ps
```

## 2. Run both Go servers (in separate terminals)

```bash
# terminal 1
cd without-redis
go mod tidy
go run main.go
# runs on :8081, queries Postgres directly

# terminal 2
cd with-redis
go mod tidy
go run main.go
# runs on :8080, checks Redis before Postgres
```

## 3. Run the load test and send metrics to InfluxDB

```bash
k6 run --out influxdb=http://localhost:8086/k6 k6/load-test.js
```

The `--out influxdb=...` flag sends k6 metrics (latency, request count, etc.)
to InfluxDB in real time, including the `scenario` tag (`tanpa_redis` /
`dengan_redis`) automatically attached by k6 on each request. This makes it
easy to split and compare per scenario in Grafana.

## 4. Open Grafana and view the dashboard

1. Open `http://localhost:3000` (anonymous login is enabled, so it goes
   straight to Admin view without manual login).
2. Open dashboard **"Redis vs Tanpa Redis - k6 Load Test"**. It is
   auto-provisioned from `grafana/provisioning/dashboards/redis-vs-no-redis.json`,
   so no manual import is needed.
3. The dashboard has 6 panels:
   - **Response time per scenario** — both `tanpa_redis` and `dengan_redis`
     lines in one chart.
   - **Request rate (req/s) per scenario** — throughput for each scenario.
   - **p95 response time per scenario** — direct bar chart comparison;
     higher value means slower response.
   - **Error rate per scenario** — verifies latency differences are not just
     caused by failures in one scenario.
   - **Cache hit ratio (dengan_redis)** — pie chart showing, from all requests
     in `dengan_redis`, how many were served by Redis (`redis-cache`) versus
     fallback to Postgres (`postgres`, when cache is missed or expired).
   - **Response time: redis-cache vs postgres** — the most direct proof of
     cache effect: compares response time by actual data source (not only by
     scenario), showing pure difference between “served from RAM” vs “served
     from database”, regardless of scenario origin.
4. Run the load test from step 3 while the dashboard is open. All panels
   update in real time (5-second refresh).

If you want to customize further, edit
`grafana/provisioning/dashboards/redis-vs-no-redis.json` directly. Queries use
standard InfluxQL, so changes are straightforward in Grafana's panel editor.

## 5. What to watch in Grafana

### Why are the colors different?

Panel colors are **not auto-assigned by Grafana**. They are explicitly fixed
in `fieldConfig.overrides` in the dashboard JSON, using `byRegexp` matchers
for series names.

```json
{ "matcher": { "id": "byRegexp", "options": ".*tanpa_redis.*" },
  "properties": [{ "id": "color", "value": { "fixedColor": "red" } }] }

{ "matcher": { "id": "byRegexp", "options": ".*dengan_redis.*" },
  "properties": [{ "id": "color", "value": { "fixedColor": "green" } }] }
```

The same encoding is used in panels 5 and 6: `redis-cache` -> green,
`postgres` -> red. This is intentional: **green = fast path, red = slower
path**, regardless of actual value.

One note: panels 3 and 4 (bar charts) also define threshold-based coloring
in `fieldConfig.defaults` (green < 200ms, yellow 200-500ms, red > 500ms).
Because explicit overrides take precedence over defaults, threshold coloring
does not apply to series already matched by override names.

### Panel-by-panel interpretation

**Panel 1 — Response time over time**

- `tanpa_redis` (red): 1,000 VUs all query Postgres directly.
  With `sleep(0.1)` between requests, this is roughly 900 req/s competing for
  DB connections. Postgres connection pool saturates quickly; latency climbs
  sharply and may become unstable (for example, 100ms-2,000ms).
- `dengan_redis` (green): There is usually a small initial spike (early cache
  misses still go to Postgres), but `singleflight.Group` prevents duplicate DB
  fetches for the same ID. Once Redis warms up, latency drops to
  sub-millisecond and stays flat.

Healthy pattern: green stays far below red after the first ~5-6 seconds.

**Panel 2 — Request rate (req/s) over time**

- `tanpa_redis` (red): Throughput is Postgres-limited. It may start high,
  then drop or oscillate as DB connection queues rise and fall.
- `dengan_redis` (green): Redis serves from memory for cache hits, so
  throughput is typically higher and more stable throughout the test.

The wider the gap, the larger the caching benefit.

**Panel 3 — p95 response time (bar chart)**

Single aggregate metric (95th percentile for each scenario). Default threshold
reference: green < 200ms, yellow 200-500ms, red > 500ms.

- `tanpa_redis`: Under 1,000 VUs hitting Postgres directly, p95 often lands in
  500ms-2,000ms.
- `dengan_redis`: After warm-up, p95 should usually be < 50ms.

**Panel 4 — Error rate (bar chart)**

This is one of the most important differences in production behavior,
not only speed.

- `tanpa_redis`: The `not-redis` server forwards **request context** directly
  to DB queries. Under heavy load, many clients timeout/disconnect first,
  canceling context and causing query failures (`context.Canceled`). Connection
  pool exhaustion can increase error rate further.
- `dengan_redis`: The `redis` server uses `context.WithTimeout(
  context.Background(), 5s)` inside singleflight, so DB work is **decoupled**
  from a single client cancellation. A disconnected client does not cancel the
  in-flight query awaited by other goroutines. Error rate should stay near zero.

**Panel 5 — Cache hit ratio (pie chart)**

Tracks `X-Source` header values through custom k6 metric `cache_source`.
With 1,000 products, random IDs in range 1-1,000, and 60-second TTL:

Warm-up is fast. After ~5,000 requests (~6 seconds at 900 req/s), nearly all
IDs are already in Redis. Expected pattern: **green slice (redis-cache)
dominates at around 85-95%+**. A small red slice is normal cold-start miss.

**Panel 6 — Response time: redis-cache vs postgres (actual source)**

This panel gives the clearest direct evidence of cache impact. It cuts across
scenarios and compares latency by actual source:

- `redis-cache` (green): in-memory Redis GET, often **< 2ms**.
- `postgres` (red): full DB round-trip, often **10ms-500ms+** under load.

The gap between these bars is the per-request cost saved on every cache hit.

### Performance improvement or configuration issue?

The differences shown in this dashboard indicate **real performance
improvement from the caching layer**, not measurement artifacts or
misconfiguration.

| Aspect | Status |
|---|---|
| Color mapping | Intentional, not a bug |
| Overrides suppress threshold colors | Minor design side effect, not harmful |
| `singleflight` for thundering herd control | Correct and effective |
| Decoupled context inside singleflight | Correct, prevents cascading cancellation |
| 60s TTL for product data | Reasonable for read-heavy catalog data |
| `not-redis` using request context for DB | Correct for that service; expected to be more cancellation-prone under load |
| No cache pre-warming | Acceptable for demo; in production, consider startup warm-up |

- Compare Postgres pressure directly from the database:
  ```bash
  docker exec -it redis-demo-postgres-1 psql -U demo -d redis_demo -c "SELECT count(*) FROM pg_stat_activity WHERE datname = 'redis_demo';"
  ```
  Run this while each scenario is active to compare active Postgres connections.

## Why use real Postgres instead of simulated sleep?

Because this reflects real behavior: TCP connections, query parsing,
index scanning, and result serialization, not artificial delay. It also opens
room for realistic follow-up experiments, for example:

- Compare indexed vs non-indexed queries.
- Compare simple query (`WHERE id = $1`) vs heavier query (JOIN, aggregate)
  to see how cache impact grows as query cost increases.
- Monitor active Postgres connections in both scenarios via `pg_stat_activity`.

## Why InfluxDB + Grafana instead of only k6 terminal summary?

k6 terminal output is mostly final aggregate numbers. With InfluxDB + Grafana,
every request is stored with a timestamp, so you can inspect time-based trends
during the run. For example: exactly when cache became warm and latency dropped,
or whether latency spikes happened at specific moments that are invisible in
final averages.