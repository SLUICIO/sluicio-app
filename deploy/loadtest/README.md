<!-- SPDX-License-Identifier: Apache-2.0 -->

# Load tests

How Sluicio's pages and ClickHouse cost grow with telemetry volume, the number of integrations and the number of people reading, on a cell held to roughly what one of two cells on a 4 vCPU / 7.5 GB host gets. Results belong in a report, not in this repository.

## What is here

| Part | What it does |
|---|---|
| `docker-compose.yml` | A throwaway cell (project `sluicio-load`): Postgres, ClickHouse (2 CPUs, 3 GB), cell-api (1 CPU, 1 GB), cell-ingest (1 CPU, 512 MB). Ports 15433, 18123, 19000, 18081, 14318, so it never meets a development cell. `LOAD_PROJECT` and the `LOAD_*_PORT` variables run a second one beside it. |
| `services/cell-ingest/cmd/seed-load` | A month of telemetry of an estate shaped like a customer cell, written straight into ClickHouse with cell-ingest's own rows and insert, plus the configuration that reads it; with `-otlp`, live traffic through cell-ingest at a set rate of spans, logs and metric series. |
| `services/cell-api/cmd/load-driver` | `setup` applies that configuration through the API; `warm` fills the per-day caches; `run` puts simulated people on the cell and reports latency per endpoint, ClickHouse CPU and bytes, the costliest queries, the work per background job, how much slower the pages are while a background job runs, and a verdict. |
| `loadtest.sh` | One command per step, `matrix` for a fixed set of steps, `limits` for every ramp. |
| `ramp.sh` | Ramps one dimension until the cell breaks, then bisects. |
| `gate-budget.json` | The nightly gate's budget: the most ClickHouse bytes and CPU one request of each page read may cost. |

## The estate

60 integrations by default, with volume skewed so a few carry most of the traffic:

- **chain** (60%): two to five dedicated services, one member each.
- **shared** (20%): through a shared ESB, told apart by an `integration.flow` condition on the ESB members.
- **descendants** (10%): through a shared B2B hub, selected by `ServiceName = b2b-hub AND http.route = ...` with include-descendants, so the translator spans below the hub come along although they do not carry the route.
- **prefix** (10%): batch jobs matched by a `service.name` prefix.
- Platform traffic (5%) that belongs to no integration.

Every trace is one tree across services in one environment. The environment is on the resource under the key `environment` (`prd`, `acc`, `test`), with the cell set to read that key and alias `prd` to production; `-env-key deployment.environment.name` writes OpenTelemetry's own key instead. About 1.5% of traces fail with an exception event, 2% wait minutes in a queue between two hops, 0.4% stop without an error. Span attribute maps are about 650 bytes a row, as on customer cells. Logs follow the spans and three metrics are scraped per service every ten minutes. A dozen completion rules and twenty error rules give the alert engine its usual work, and one dashboard shows every integration.

## Running it

From the repository root. A month of retention needs a licence with long retention; without one the cell keeps 14 days and the oldest half of the estate is dropped.

```bash
LOAD_LICENSE_ENV_FILE=path/to/env-with-SLUICIO_LICENSE_KEY deploy/loadtest/loadtest.sh up
```

```bash
deploy/loadtest/loadtest.sh estate 6000000 60
```

```bash
deploy/loadtest/loadtest.sh step 5 "" production
```

`estate SPANS INTEGRATIONS` resets the cell's integrations, imports the configuration, writes the month and starts a writer that keeps adding live traffic at the same rate. `step USERS DASHBOARD_ENV PAGE_ENV` runs one step (`LOAD_DURATION`, default 10m); the defaults are what the frontend reads: the dashboard over every environment, an integration page on production. `step 0` measures the cell with nobody on it. `matrix` runs every step of the report in order, which takes hours. Results land in `loadtest-results/` as JSON and text.

```bash
deploy/loadtest/loadtest.sh destroy
```

## Finding the limit

`ramp.sh DIMENSION [values...]` raises one dimension with the others at the baseline (6M spans over 30 days, 60 integrations, 5 users, live traffic at the history's own rate) until a 5-minute step breaks, then bisects twice between the last step that held and the first that broke. Dimensions: `volume` (stored spans), `users`, `integrations`, `ingest-spans`, `ingest-logs`, `ingest-points` (live rates through cell-ingest) and `cardinality` (metric series). Each step's JSON and text land in `loadtest-results/ramp-<dimension>-<tag>/`, one line per step in `loadtest-results/ramps.tsv`.

A step breaks when any of these fails:

- the dashboard is complete (a whole pass) in under 3 s at p95;
- an integration page's detail answers in under 2 s at p95, with under 1% of page reads failing;
- ingest keeps up: the heartbeat lag stays under 30 s and does not grow, no batch is rejected or retried, every signal delivers 90% of the rate asked, and ClickHouse delays, rejects or fails no insert;
- ClickHouse stays within its memory: no MEMORY_LIMIT_EXCEEDED, no OOM kill or restart of any container;
- merges keep up: the active parts do not keep growing;
- the background jobs (facet pass, alert engine, catalog discovery) finish within their interval.

Settings: `RAMP_TAG` names the hardware in the results; `RAMP_STEP` the step length; `RAMP_BASE_SPANS` the baseline volume, for a dimension whose baseline should hold the page criteria on a small cell; `RAMP_FRESH=1` rewrites the estate first, so a ramp does not read what the last one left in the last hour; `RAMP_EXTRA` passes driver flags such as `-skip-pages` (judge ingest alone) or `-dashboard-range 24h`; `RAMP_FULL=0` stops the volume and users ramps at the first break instead of running every value so each criterion's own limit shows. The other dimensions first measure the baseline and record, but do not judge, a criterion it already breaks. `loadtest.sh limits` runs the volume and users ramps on ClickHouse at 2 CPU / 3 GB and 4 CPU / 8 GB, then the rest at the small size.

Steps are 5 minutes and the facet pass runs every 15, so whether a step catches it moves p95 near a limit: read a limit as a band, not a line.

## What a simulated person does

Recorded from a browser against the cell, not guessed:

- **Dashboard tab:** the integration list from Postgres (`stats=defer`) beside `/services` and `/systems`, then the numbers ten integrations at a time with up to three batches in flight, with sparkline series; ten seconds after a pass ends, the next.
- **Integration tab:** on opening, the detail, flow, completion firings, error breakdown, environments and tags side by side; every ten seconds the detail, flow and completion firings again; another integration every minute.
- **Both tabs:** the app shell polls the errors feed and pending proposals once a minute.
- **Metrics tab** (`-metrics-tab`, in the metric ramps): on moving to an integration, the metric catalog beside the fields, then the first metric's chart.

## Reading the result

Endpoint latencies are measured at the client, so they include cell-api. ClickHouse's side comes from its own bookkeeping: server-wide CPU from `system.events` (merges and inserts included), per query from `system.query_log`. cell-api does not tag its queries, so the per-job split recognises each job by SQL only it writes (`load-driver/jobs.go`); the open-error scan, the environment listing and the service list are read by pages and background loops alike and are reported as shared. Container CPU and memory come from `podman stats`, as the change in CPU time between samples. Ingest lag is the delay until the sender's heartbeat (service `loadgen-heartbeat`, stamped when sent) can be read. Before each ramp step `load-driver warm` reads every integration once, so the open-error history kept per day is read outside the step, as it is on a cell that has been running.

## The nightly gate

`.github/workflows/perf-gate.yml` runs `loadtest.sh gate` every night and by hand from the Actions tab. It builds the images from the commit, writes a week of flat traffic (the same every hour and every day, so it does not matter when it runs) for 32 integrations shaped like a customer cell (`-attrs lean -logs-per-span 2.9 -metric-interval 45s`), 3M spans, with a week of retention (no licence needed), and puts 3 users on it for 4 minutes, the dashboard over a day (the hourly rollups) and the pages over an hour (the minute rollups). It fails when a check of the verdict fails, and when one request of an endpoint costs ClickHouse more than `gate-budget.json` allows.

Before it measures, it waits until the rollups reach back over the week and the minute rollups over their day, as on a cell that has been running: until then the open errors read the part not yet rolled from spans, a month of it on every view, and the step would measure a cell still catching up. A fresh cell rebuilds a few integration-days a tick, so the gate runs cell-api with a rollup tick of 2 s (`ROLLUP_INTERVAL`, `GATE_ROLLUP_INTERVAL` here) until they have, then restarts it on the shipped minute for the measured step: at two seconds every tick rewrites the last ten minutes of every integration, and the merges took ClickHouse past its memory.

cell-api tags each ClickHouse read with the route that sent it (`log_comment` in `system.query_log`), so the driver adds up bytes and CPU per route and divides by the requests it sent there. Bytes read are the main measure: they do not move with a noisy neighbour on a shared runner, and they are what a read that scans every span of its window inflates. CPU per request is held too, with more room. Untagged reads are the background loops'; their bytes a minute are held without the facet pass, the resource-attribute snapshot and the hourly rollups, which a few minutes catch or miss by luck.

To run it locally beside another stack, give it a project and ports of its own:

```bash
export LOAD_PROJECT=sluicio-gate LOAD_PG_PORT=25433 LOAD_CH_HTTP_PORT=25123 LOAD_CH_PORT=25900 LOAD_API_PORT=25081 LOAD_INGEST_PORT=25318
deploy/loadtest/loadtest.sh up && deploy/loadtest/loadtest.sh gate
deploy/loadtest/loadtest.sh destroy
```

What it catches and what it does not: a read that walks the spans on every request shows at once (stats that bypass the rollups and their cache read 271 MiB a request against a budget of 15, while the dashboard's p95 stayed under a second). A read behind a shared cache is diluted by it: a day's window is cached for six minutes, longer than the step, so a scan there costs once per integration and moves the per-request figure by a fraction. At a few thousand spans an hour an hour of spans costs about what its minute rollups do, so the gate leans on the day's window for the rollup paths.

The result is `loadtest-results/gate.json` (`page_reads` and `background_reads`) and the same as text. When a change makes a read legitimately dearer, or cheaper, measure it this way and set the budget to about twice what it reads, so a scan of the window, which costs many times more, still trips it.
