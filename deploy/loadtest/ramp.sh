#!/usr/bin/env bash
# SPDX-License-Identifier: FSL-1.1-Apache-2.0
#
# Find where one cell's limit is (deploy/loadtest/README.md): ramp one
# dimension at a time, the others at the baseline, until a step breaks a
# criterion of load-driver's verdict, then bisect twice between the last
# step that held and the first that broke. Run from the repository root,
# with the stack up (loadtest.sh up).
#
#   deploy/loadtest/ramp.sh volume        [spans...]    stored spans over 30 days
#   deploy/loadtest/ramp.sh users         [users...]    people with the dashboard and a page open
#   deploy/loadtest/ramp.sh integrations  [count...]
#   deploy/loadtest/ramp.sh ingest-spans  [spans/s...]  live traffic through cell-ingest
#   deploy/loadtest/ramp.sh ingest-logs   [logs/s...]
#   deploy/loadtest/ramp.sh ingest-points [points/s...]
#   deploy/loadtest/ramp.sh cardinality   [series...]   metric series, one point a minute each
#
# Baseline: 6M spans over 30 days (one customer cell), 60 integrations, 5
# users, live traffic at the history's own rate; RAMP_BASE_SPANS changes
# the volume, for a dimension whose baseline should hold the page criteria
# on a small cell, RAMP_INTEGRATIONS the integrations, RAMP_SEED_FLAGS the
# estate's shape (seed-load flags), and RAMP_USERS the users (0 finds where ingest itself
# stops, with no page reads competing). Steps last $RAMP_STEP
# (default 5m). $RAMP_TAG names the hardware in the results (default
# "ch2x3"). Every step goes to $LOAD_OUT/ramp-<dimension>-<tag>/ and one
# line per step to $LOAD_OUT/ramps.tsv.
#
# Volume and users run every value even past the first break, so each
# criterion's own limit shows (RAMP_FULL=0 stops at the first). The other
# dimensions first measure the baseline, and a criterion it already breaks
# is recorded but not judged: it cannot be the one that dimension breaks.
# In the metric ramps the users also open an integration's Metrics tab.
# RAMP_EXTRA passes more driver flags, e.g. RAMP_EXTRA="-dashboard-range 24h".

set -euo pipefail

OUT="${LOAD_OUT:-./loadtest-results}"
STEP="${RAMP_STEP:-5m}"
TAG="${RAMP_TAG:-ch2x3}"
SEED="${LOAD_SEED:-1}"
ENV_KEY="${LOAD_ENV_KEY:-environment}"
BASE_SPANS="${RAMP_BASE_SPANS:-6000000}"
BASE_INTEGRATIONS="${RAMP_INTEGRATIONS:-60}"
# RAMP_SEED_FLAGS shapes the estate (seed-load flags), e.g. a cell like
# Maxbo's: "-attrs lean -logs-per-span 2.9 -metric-interval 45s".
read -r -a SEED_FLAGS <<<"${RAMP_SEED_FLAGS:-}"
BASE_USERS="${RAMP_USERS:-5}"
# The stack's project, runtime and ports, as loadtest.sh reads them.
PROJECT="${LOAD_PROJECT:-sluicio-load}"
RUNTIME="${LOAD_RUNTIME:-podman}"
CH_HTTP="http://127.0.0.1:${LOAD_CH_HTTP_PORT:-18123}"
CH_NATIVE="127.0.0.1:${LOAD_CH_PORT:-19000}"
INGEST="http://127.0.0.1:${LOAD_INGEST_PORT:-14318}"
TO_STACK=(-api "http://127.0.0.1:${LOAD_API_PORT:-18081}" -clickhouse "$CH_HTTP")
WATCH=(-runtime "$RUNTIME" -containers "$PROJECT-clickhouse-1,$PROJECT-cell-api-1,$PROJECT-cell-ingest-1,$PROJECT-postgres-1")
CH=(curl -fsS "$CH_HTTP/")

mkdir -p "$OUT/bin"
go build -o "$OUT/bin/" ./services/cell-ingest/cmd/seed-load ./services/cell-api/cmd/load-driver
SEED_LOAD="$OUT/bin/seed-load"
DRIVER="$OUT/bin/load-driver"
STATE="$OUT/estate.state" # "<spans> <integrations> <next data seed>"
SENDER_PID="$OUT/sender.pid"
STATS="$OUT/sender.json"

log() { echo "ramp: $(date +%H:%M:%S) $*" >&2; }

state() {
    if [[ -f "$STATE" ]]; then cat "$STATE"; else echo "0 0 100"; fi
}

stop_sender() {
    if [[ -f "$SENDER_PID" ]]; then
        kill "$(cat "$SENDER_PID")" 2>/dev/null || true
        rm -f "$SENDER_PID"
        sleep 2
    fi
    # loadtest.sh's direct writer, if it was left running.
    if [[ -f "$OUT/follow.pid" ]]; then
        kill "$(cat "$OUT/follow.pid")" 2>/dev/null || true
        rm -f "$OUT/follow.pid"
    fi
}

# start_sender SPANS INTEGRATIONS [seed-load OTLP flags...]: live traffic
# through cell-ingest; without a -span-rate, at the history's own rate.
start_sender() {
    local spans="$1" n="$2"
    shift 2
    stop_sender
    rm -f "$STATS"
    nohup "$SEED_LOAD" -no-backfill -follow -otlp "$INGEST" -spans "$spans" -integrations "$n" \
        -seed "$SEED" -env-key "$ENV_KEY" -stats "$STATS" ${SEED_FLAGS[@]+"${SEED_FLAGS[@]}"} "$@" >"$OUT/sender.log" 2>&1 &
    echo $! >"$SENDER_PID"
}

# settle waits for the merges a backfill left behind, at most ten minutes,
# so a step measures the cell at rest rather than the backfill.
settle() {
    for _ in $(seq 1 60); do
        n="$("${CH[@]}" --data "SELECT count() FROM system.merges WHERE database = 'telemetry'")"
        [[ "$n" == "0" ]] && return 0
        sleep 10
    done
    log "merges still running after ten minutes"
}

# die stops the ramp. estate runs inside "if apply", where bash ignores
# set -e, so a failed write must stop it by hand: measuring a half-written
# estate would report a volume the cell never held.
die() {
    log "$*"
    stop_sender
    exit 1
}

# estate SPANS INTEGRATIONS: make the stored history SPANS spans over 30
# days for INTEGRATIONS integrations. More spans than stored are appended
# (new traces, a fresh data seed); fewer, or other integrations, rewrite it.
estate() {
    local want="$1" n="$2" cur ncur dseed
    read -r cur ncur dseed <<<"$(state)"
    stop_sender
    if [[ "$n" != "$ncur" ]]; then
        "$SEED_LOAD" -clickhouse "$CH_NATIVE" -no-backfill -integrations "$n" -seed "$SEED" -env-key "$ENV_KEY" -setup-out "$OUT/setup-$n.json" || die "setup file failed"
        "$DRIVER" setup "${TO_STACK[@]}" -reset -setup "$OUT/setup-$n.json" || die "setup failed"
        cur=0
    fi
    if (( want > cur )) && (( cur > 0 )); then
        log "appending $((want - cur)) spans to $cur"
        "$SEED_LOAD" -clickhouse "$CH_NATIVE" -spans "$((want - cur))" -integrations "$n" -seed "$SEED" -data-seed "$dseed" -env-key "$ENV_KEY" ${SEED_FLAGS[@]+"${SEED_FLAGS[@]}"} || die "appending to $want spans failed"
    elif (( want != cur )); then
        log "writing $want spans afresh"
        "$SEED_LOAD" -clickhouse "$CH_NATIVE" -truncate -spans "$want" -integrations "$n" -seed "$SEED" -data-seed "$dseed" -env-key "$ENV_KEY" ${SEED_FLAGS[@]+"${SEED_FLAGS[@]}"} || die "writing $want spans failed"
    fi
    echo "$want $n $((dseed + 1))" >"$STATE"
    settle
}

# step DIMENSION VALUE USERS [driver flags...]: one measured step; its
# verdict is the exit status.
SKIP=""
# EXTRA are driver flags every step of this ramp takes.
EXTRA=()

step() {
    local dim="$1" value="$2" users="$3"
    shift 3
    [[ -n "$SKIP" ]] && set -- "$@" -skip "$SKIP"
    (( ${#EXTRA[@]} )) && set -- "$@" "${EXTRA[@]}"
    local dir="$OUT/ramp-$dim-$TAG"
    mkdir -p "$dir"
    # What the cell reads once a day per scope (the open-error history) is
    # read here, not in the step: a step measures the steady state, and a
    # ramp crosses restarts and midnight UTC.
    "$DRIVER" warm "${TO_STACK[@]}" >&2 || true
    sleep 60 # let the sender reach its rate and the users' first pass go by
    local rc=0
    "$DRIVER" run "${TO_STACK[@]}" "${WATCH[@]}" -users "$users" -duration "$STEP" -ingest-stats "$STATS" -label "$dim=$value ($TAG)" \
        -out "$dir/$value.json" "$@" >"$dir/$value.txt" 2>&1 || rc=$?
    local failed
    failed="$(jq -r '.verdict.failed // [] | join(", ")' "$dir/$value.json" 2>/dev/null || echo "no result")"
    printf '%s\t%s\t%s\t%s\t%s\t%s\n' "$(date +%FT%T)" "$TAG" "$dim" "$value" "$([[ $rc == 0 ]] && echo holds || echo breaks)" "$failed" >>"$OUT/ramps.tsv"
    log "$dim=$value: $([[ $rc == 0 ]] && echo holds || echo "breaks ($failed)")"
    return "$rc"
}

# apply DIMENSION VALUE: put the cell at VALUE of the dimension, the rest
# at the baseline, and measure it.
apply() {
    local dim="$1" v="$2"
    case "$dim" in
    volume)
        estate "$v" "$BASE_INTEGRATIONS"
        start_sender "$v" "$BASE_INTEGRATIONS"
        step "$dim" "$v" "$BASE_USERS"
        ;;
    users)
        estate "$BASE_SPANS" "$BASE_INTEGRATIONS"
        start_sender "$BASE_SPANS" "$BASE_INTEGRATIONS"
        step "$dim" "$v" "$v"
        ;;
    integrations)
        estate "$BASE_SPANS" "$v"
        start_sender "$BASE_SPANS" "$v"
        step "$dim" "$v" "$BASE_USERS"
        ;;
    ingest-spans)
        estate "$BASE_SPANS" "$BASE_INTEGRATIONS"
        start_sender "$BASE_SPANS" "$BASE_INTEGRATIONS" -span-rate "$v"
        step "$dim" "$v" "$BASE_USERS"
        ;;
    ingest-logs)
        estate "$BASE_SPANS" "$BASE_INTEGRATIONS"
        start_sender "$BASE_SPANS" "$BASE_INTEGRATIONS" -log-rate "$v"
        step "$dim" "$v" "$BASE_USERS"
        ;;
    ingest-points)
        # Points per second as series reporting every ten seconds.
        estate "$BASE_SPANS" "$BASE_INTEGRATIONS"
        start_sender "$BASE_SPANS" "$BASE_INTEGRATIONS" -series "$((v * 10))" -metric-every 10s
        step "$dim" "$v" "$BASE_USERS"
        ;;
    cardinality)
        estate "$BASE_SPANS" "$BASE_INTEGRATIONS"
        start_sender "$BASE_SPANS" "$BASE_INTEGRATIONS" -series "$v" -metric-every 1m
        step "$dim" "$v" "$BASE_USERS"
        ;;
    *)
        echo "unknown dimension $dim" >&2
        exit 2
        ;;
    esac
}

dim="${1:?dimension}"
shift
# RAMP_FRESH=1 rewrites the estate before the ramp. A ramp of ingest rates
# leaves a last hour hundreds of times denser than the history, and the
# next ramp's pages would read it: each ramp should start from the same
# cell, not from what the last one left.
if [[ "${RAMP_FRESH:-0}" == 1 ]]; then
    rm -f "$STATE"
fi
case "$dim" in
volume) values=("${@:-1000000 3000000 6000000 15000000 40000000 100000000 200000000}") ;;
users) values=("${@:-1 5 20 50}") ;;
integrations) values=("${@:-20 60 120 250 500}") ;;
ingest-spans) values=("${@:-100 200 400 800 1600 3200 6400 12800}") ;;
ingest-logs) values=("${@:-200 400 800 1600 3200 6400 12800 25600}") ;;
ingest-points) values=("${@:-100 200 400 800 1600 3200 6400 12800}") ;;
cardinality) values=("${@:-1000 10000 100000 300000 1000000}") ;;
*)
    sed -n '4,22p' "$0"
    exit 2
    ;;
esac
read -r -a values <<<"${values[*]}"
# Metric ramps put the Metrics tab in front of the users, so the pages
# feel the series too, not only ingest.
case "$dim" in ingest-points | cardinality) EXTRA=(-metrics-tab) ;; esac
# RAMP_EXTRA adds driver flags to every step, e.g. "-dashboard-range 24h".
# shellcheck disable=SC2206
[[ -n "${RAMP_EXTRA:-}" ]] && EXTRA+=(${RAMP_EXTRA})

full=0
case "$dim" in volume | users) full="${RAMP_FULL:-1}" ;; esac
if [[ "$full" != 1 ]]; then
    # The baseline, so a criterion it already breaks is not blamed on this
    # dimension.
    estate "$BASE_SPANS" "$BASE_INTEGRATIONS"
    start_sender "$BASE_SPANS" "$BASE_INTEGRATIONS"
    step "$dim" baseline "$BASE_USERS" || true
    SKIP="$(jq -r '.verdict.failed // [] | join(",")' "$OUT/ramp-$dim-$TAG/baseline.json")"
    [[ -n "$SKIP" ]] && log "the baseline already breaks: $SKIP (recorded, not judged)"
fi

good="" bad=""
for v in "${values[@]}"; do
    if apply "$dim" "$v"; then
        [[ -z "$bad" ]] && good="$v"
    else
        [[ -z "$bad" ]] && bad="$v"
        [[ "$full" == 1 ]] || break
    fi
done

# Two bisections between the last step that held and the first that
# broke: geometric for volumes and rates, arithmetic for counts of people
# and integrations.
if [[ -n "$bad" && -n "$good" ]]; then
    for _ in 1 2; do
        case "$dim" in
        users | integrations) mid=$(((good + bad) / 2)) ;;
        *) mid="$(awk -v a="$good" -v b="$bad" 'BEGIN { printf "%d", sqrt(a * b) }')" ;;
        esac
        [[ "$mid" == "$good" || "$mid" == "$bad" ]] && break
        if apply "$dim" "$mid"; then good="$mid"; else bad="$mid"; fi
    done
fi
stop_sender
log "$dim ($TAG): holds at ${good:-nothing tried held}, breaks at ${bad:-nothing tried broke}"
printf '%s\t%s\t%s\tlimit\theld %s\tbroke %s\n' "$(date +%FT%T)" "$TAG" "$dim" "${good:--}" "${bad:--}" >>"$OUT/ramps.tsv"
