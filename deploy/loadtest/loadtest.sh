#!/usr/bin/env bash
# SPDX-License-Identifier: FSL-1.1-Apache-2.0
#
# One command per load-test step (deploy/loadtest/README.md). Run from the
# repository root.
#
#   deploy/loadtest/loadtest.sh up                       # start the stack
#   deploy/loadtest/loadtest.sh estate 6000000 60        # spans, integrations: data + config
#   deploy/loadtest/loadtest.sh step 5 "" production     # users, dashboard env, page env ("" = all)
#   deploy/loadtest/loadtest.sh matrix                   # every step of the report, in order (hours)
#   deploy/loadtest/loadtest.sh limits                   # every ramp of ramp.sh on two sizes (most of a day)
#   deploy/loadtest/loadtest.sh gate                     # the nightly gate: a small estate, its budget
#   deploy/loadtest/loadtest.sh down                     # stop it, keep the volumes
#   deploy/loadtest/loadtest.sh destroy                  # remove it and its data
#
# Results go to $LOAD_OUT (default ./loadtest-results, which git ignores:
# results belong in a report, not in the repository). Step length is $LOAD_DURATION
# (default 10m); the seed and the environment key are $LOAD_SEED and
# $LOAD_ENV_KEY. A month of retention needs a licence: LOAD_LICENSE_ENV_FILE
# names an env file whose SLUICIO_LICENSE_KEY line is handed to cell-api
# (read here, never printed).
#
# A second stack runs beside the first under its own LOAD_PROJECT
# (default sluicio-load) with its own host ports: LOAD_PG_PORT,
# LOAD_CH_HTTP_PORT, LOAD_CH_PORT, LOAD_API_PORT and LOAD_INGEST_PORT.
# LOAD_RUNTIME is podman or docker (a GitHub runner has docker).

set -euo pipefail

PROJECT="${LOAD_PROJECT:-sluicio-load}"
RUNTIME="${LOAD_RUNTIME:-podman}"
export LOAD_PG_PORT="${LOAD_PG_PORT:-15433}" LOAD_CH_HTTP_PORT="${LOAD_CH_HTTP_PORT:-18123}" LOAD_CH_PORT="${LOAD_CH_PORT:-19000}" \
    LOAD_API_PORT="${LOAD_API_PORT:-18081}" LOAD_INGEST_PORT="${LOAD_INGEST_PORT:-14318}"
COMPOSE=("$RUNTIME" compose -p "$PROJECT" -f deploy/loadtest/docker-compose.yml)
API="http://127.0.0.1:$LOAD_API_PORT"
CH_HTTP="http://127.0.0.1:$LOAD_CH_HTTP_PORT"
# Every driver command talks to this stack, and a run watches its
# containers, never another stack's.
TO_STACK=(-api "$API" -clickhouse "$CH_HTTP")
WATCH=(-runtime "$RUNTIME" -containers "$PROJECT-clickhouse-1,$PROJECT-cell-api-1,$PROJECT-cell-ingest-1,$PROJECT-postgres-1")
CH_NATIVE="127.0.0.1:$LOAD_CH_PORT"
OUT="${LOAD_OUT:-./loadtest-results}"
DURATION="${LOAD_DURATION:-10m}"
SEED="${LOAD_SEED:-1}"
ENV_KEY="${LOAD_ENV_KEY:-environment}"
FOLLOW_PID="$OUT/follow.pid"
DAYS="${LOAD_DAYS:-30}"
# LOAD_SEED_FLAGS shapes the estate (seed-load flags), as RAMP_SEED_FLAGS
# does a ramp's; LOAD_STEP_FLAGS adds driver flags to a step.
read -r -a SEED_FLAGS <<<"${LOAD_SEED_FLAGS:-}"
read -r -a STEP_FLAGS <<<"${LOAD_STEP_FLAGS:-}"

mkdir -p "$OUT/bin"
# Built, not `go run`: the live writer runs in the background and must be
# the process the pid file names.
go build -o "$OUT/bin/" ./services/cell-ingest/cmd/seed-load ./services/cell-api/cmd/load-driver
SEED_LOAD="$OUT/bin/seed-load"
DRIVER="$OUT/bin/load-driver"

stop_follow() {
    if [[ -f "$FOLLOW_PID" ]]; then
        kill "$(cat "$FOLLOW_PID")" 2>/dev/null || true
        rm -f "$FOLLOW_PID"
    fi
}

# wait_api waits for cell-api and for ClickHouse: changing ClickHouse's
# limits recreates it, and the first query of the next step must not meet
# a server still starting.
wait_api() {
    for _ in $(seq 1 90); do
        if curl -fsS "$API/healthz" >/dev/null 2>&1 &&
            curl -fsS "$CH_HTTP/" --data "SELECT count() FROM telemetry.traces" >/dev/null 2>&1; then
            return 0
        fi
        sleep 2
    done
    echo "cell-api or ClickHouse did not come up" >&2
    exit 1
}

# wait_rollups N DAYS waits until the rollups of all N integrations reach
# back over the DAYS of retention and the minute rollups over their day.
# Until then the pages read the part not yet rolled from spans, the open
# errors a month of it, and a step would measure a cell still catching
# up: on a cell that has been running they are always there.
wait_rollups() {
    local n="$1" days="$2" got=""
    for _ in $(seq 1 180); do
        got="$("${COMPOSE[@]}" exec -T postgres psql -U controlplane -d controlplane -Atc "
            SELECT count(*) FROM integration_rollup_state s JOIN integrations i ON i.id = s.integration_id
            WHERE s.covered_from <= date_trunc('day', now() - interval '$days days')
              AND s.errors_from <= s.covered_from
              AND s.minutes_from <= now() - interval '23 hours 50 minutes'" 2>/dev/null || echo 0)"
        [[ "$got" == "$n" ]] && return 0
        sleep 10
    done
    echo "the rollups of $n integrations did not reach back $days days in 30 minutes ($got did)" >&2
    exit 1
}

case "${1:-}" in
up)
    if [[ -n "${LOAD_LICENSE_ENV_FILE:-}" ]]; then
        SLUICIO_LICENSE_KEY="$(sed -n 's/^SLUICIO_LICENSE_KEY=//p' "$LOAD_LICENSE_ENV_FILE" | tail -n1 | tr -d "\"'")"
        export SLUICIO_LICENSE_KEY
    fi
    "${COMPOSE[@]}" up -d --build
    wait_api
    ;;
estate)
    spans="${2:?spans}"
    n="${3:-60}"
    stop_follow
    "$SEED_LOAD" -clickhouse "$CH_NATIVE" -no-backfill -integrations "$n" -seed "$SEED" -env-key "$ENV_KEY" -days "$DAYS" \
        -setup-out "$OUT/setup-$n.json"
    # Configuration first: rows written after the environment key is set
    # carry the key's column at insert, so nothing is recomputed.
    "$DRIVER" setup "${TO_STACK[@]}" -reset -setup "$OUT/setup-$n.json"
    "$SEED_LOAD" -clickhouse "$CH_NATIVE" -truncate -spans "$spans" -integrations "$n" -seed "$SEED" -env-key "$ENV_KEY" -days "$DAYS" \
        ${SEED_FLAGS[@]+"${SEED_FLAGS[@]}"}
    # Let merges settle so a step measures reads, not the backfill.
    "${COMPOSE[@]}" exec -T clickhouse clickhouse-client -q "OPTIMIZE TABLE telemetry.traces FINAL" || true
    # Live traffic at the same rate keeps the last hour full while steps run.
    nohup "$SEED_LOAD" -clickhouse "$CH_NATIVE" -no-backfill -follow -spans "$spans" -integrations "$n" -seed "$SEED" -env-key "$ENV_KEY" \
        -days "$DAYS" ${SEED_FLAGS[@]+"${SEED_FLAGS[@]}"} >"$OUT/follow.log" 2>&1 &
    echo $! >"$FOLLOW_PID"
    ;;
step)
    users="${2:?users}"
    dash="${3:-}"
    page="${4-production}"
    tag="${LOAD_TAG:-$(date +%H%M%S)-u${users}-d${dash:-all}-p${page:-all}}"
    "$DRIVER" run "${TO_STACK[@]}" "${WATCH[@]}" -users "$users" -dashboard-env "$dash" -page-env "$page" -duration "$DURATION" \
        -label "${LOAD_LABEL:-$users users, dashboard ${dash:-all}, page ${page:-all}}" -out "$OUT/$tag.json" ${STEP_FLAGS[@]+"${STEP_FLAGS[@]}"} | tee "$OUT/$tag.txt"
    ;;
gate)
    # The nightly gate (.github/workflows/perf-gate.yml): an estate small
    # enough for a standard GitHub runner, a week of flat traffic (a
    # week's retention needs no licence, and flat traffic is the same
    # whatever hour it runs), shaped like a customer cell, then a few users held to
    # the ClickHouse bytes and CPU per request in gate-budget.json. The
    # dashboard reads a day (the hourly rollups), the pages an hour (the
    # minute rollups), so a read that walks the spans instead shows on
    # either: at a few thousand spans an hour, an hour of spans costs
    # about what its rollup rows do, a day of them many times more.
    # GATE_SPANS, GATE_INTEGRATIONS, GATE_USERS and GATE_DURATION change it;
    # GATE_BUDGET names another budget.
    spans="${GATE_SPANS:-3000000}"
    n="${GATE_INTEGRATIONS:-32}"
    # A rollup tick of seconds while the rollups catch up (wait_rollups),
    # then the shipped minute again for the measured step: at two seconds
    # every tick rewrites the last ten minutes of every integration, and the
    # merges of those parts took ClickHouse past its memory.
    LOAD_ROLLUP_INTERVAL="${GATE_ROLLUP_INTERVAL:-2s}" "$0" up
    LOAD_DAYS=7 LOAD_SEED_FLAGS="-flat -attrs lean -logs-per-span 2.9 -metric-interval 45s" "$0" estate "$spans" "$n"
    wait_rollups "$n" 7
    LOAD_ROLLUP_INTERVAL="" "$0" up
    for _ in $(seq 1 60); do
        [[ "$(curl -fsS "$CH_HTTP/" --data "SELECT count() FROM system.merges WHERE database = 'telemetry'")" == "0" ]] && break
        sleep 5
    done
    # The open-error history is read once a day per scope; read it here,
    # outside the measured step, as on a cell that has been running.
    "$DRIVER" warm "${TO_STACK[@]}"
    sleep 30
    LOAD_DURATION="${GATE_DURATION:-4m}" LOAD_LABEL="nightly gate: $spans spans over 7 days, $n integrations" \
        LOAD_STEP_FLAGS="-dashboard-range 24h -budget ${GATE_BUDGET:-deploy/loadtest/gate-budget.json}" LOAD_TAG=gate \
        "$0" step "${GATE_USERS:-3}" "" production
    ;;
matrix)
    # The report's plan: at each volume an idle step, 1, 5 and 20 users as
    # the frontend reads by default (dashboard every environment, page on
    # production), 5 users with both on production and with both on every
    # environment; then 20 and 120 integrations at the middle volume, and
    # a long step so the facet pass overlaps the pages more than once.
    # LOAD_VOLUMES overrides the volumes.
    for spans in ${LOAD_VOLUMES:-6000000 15000000 40000000}; do
        "$0" estate "$spans" 60
        sleep 60
        LOAD_LABEL="${spans} spans, idle" "$0" step 0 "" production
        for u in 1 5 20; do
            LOAD_LABEL="${spans} spans, ${u} users" "$0" step "$u" "" production
        done
        LOAD_LABEL="${spans} spans, 5 users, all on production" "$0" step 5 production production
        LOAD_LABEL="${spans} spans, 5 users, all environments" "$0" step 5 "" ""
    done
    for n in 20 120; do
        "$0" estate 15000000 "$n"
        sleep 60
        LOAD_LABEL="15000000 spans, ${n} integrations, 5 users" "$0" step 5 "" production
    done
    "$0" estate 15000000 60
    sleep 60
    LOAD_DURATION=45m LOAD_LABEL="15000000 spans, 5 users, 45 minutes" "$0" step 5 "" production
    ;;
limits)
    # Where one cell's limit is: volume and users first, on ClickHouse at
    # 2 CPUs / 3 GB and at 4 CPUs / 8 GB, then the other dimensions at the
    # small size. Needs LOAD_LICENSE_ENV_FILE for the month of retention.
    : "${LOAD_LICENSE_ENV_FILE:?a month of retention needs a licence}"
    # Volumes stop at 100M: 200M spans with customer-sized attribute maps
    # need about 35 GB of traces plus room to merge, more than a
    # developer's container VM usually has. LOAD_VOLUMES overrides them.
    vols="${LOAD_VOLUMES:-1000000 3000000 6000000 15000000 40000000 100000000}"
    LOAD_CH_CPUS=2 LOAD_CH_MEMORY=3g "$0" up
    # shellcheck disable=SC2086
    RAMP_TAG=ch2x3 deploy/loadtest/ramp.sh volume $vols
    RAMP_TAG=ch2x3 deploy/loadtest/ramp.sh users
    LOAD_CH_CPUS=4 LOAD_CH_MEMORY=8g "$0" up
    # shellcheck disable=SC2086
    RAMP_TAG=ch4x8 deploy/loadtest/ramp.sh volume $vols
    RAMP_TAG=ch4x8 deploy/loadtest/ramp.sh users
    LOAD_CH_CPUS=2 LOAD_CH_MEMORY=3g "$0" up
    for d in integrations ingest-spans ingest-logs ingest-points cardinality; do
        RAMP_TAG=ch2x3 deploy/loadtest/ramp.sh "$d"
    done
    ;;
down)
    stop_follow
    "${COMPOSE[@]}" stop
    ;;
destroy)
    stop_follow
    "${COMPOSE[@]}" down -v
    ;;
*)
    sed -n '4,18p' "$0"
    exit 2
    ;;
esac
