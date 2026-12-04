<!-- SPDX-License-Identifier: Apache-2.0 -->

# Load tests

How Sluicio's pages and ClickHouse cost grow with telemetry volume, the number of integrations and the number of people reading, on a cell held to roughly what one of two cells on a 4 vCPU / 7.5 GB host gets. Results belong in a report, not in this repository.

## What is here

| Part | What it does |
|---|---|
| `docker-compose.yml` | A throwaway cell (project `sluicio-load`): Postgres, ClickHouse (2 CPUs, 3 GB), cell-api (1 CPU, 1 GB), cell-ingest. Ports 15433, 18123, 19000, 18081, 14318, so it never meets a development cell. |
| `services/cell-ingest/cmd/seed-load` | A month of telemetry of an estate shaped like a customer cell, written straight into ClickHouse with cell-ingest's own rows and insert, plus the configuration that reads it. |
| `services/cell-api/cmd/load-driver` | `setup` applies that configuration through the API; `run` puts simulated people on the cell and reports latency per endpoint, ClickHouse CPU and bytes, the costliest queries, the work per background job, and how much slower the pages are while a background job runs. |
| `loadtest.sh` | One command per step. |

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

## What a simulated person does

Recorded from a browser against the cell, not guessed:

- **Dashboard tab:** the integration list from Postgres (`stats=defer`) beside `/services` and `/systems`, then the numbers ten integrations at a time with up to three batches in flight, with sparkline series; ten seconds after a pass ends, the next.
- **Integration tab:** on opening, the detail, flow, completion firings, error breakdown, environments and tags side by side; every ten seconds the detail, flow and completion firings again; another integration every minute.
- **Both tabs:** the app shell polls the errors feed and pending proposals once a minute.

## Reading the result

Endpoint latencies are measured at the client, so they include cell-api. ClickHouse's side comes from its own bookkeeping: server-wide CPU from `system.events` (merges and inserts included), per query from `system.query_log`. cell-api does not tag its queries, so the per-job split recognises each job by SQL only it writes (`load-driver/jobs.go`); the open-error scan, the environment listing and the service list are read by pages and background loops alike and are reported as shared. Container CPU and memory come from `podman stats`, as the change in CPU time between samples.
