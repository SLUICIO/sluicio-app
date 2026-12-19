#!/usr/bin/env bash
# SPDX-License-Identifier: FSL-1.1-Apache-2.0
#
# Reset the demo cell to its golden snapshot: restore the Postgres
# control plane (erasing visitor changes), truncate the telemetry
# tables, and bounce cell-api. The continuous demo-seeder immediately
# starts refilling fresh telemetry.
#
# Schedule it (cron, as root — hourly on the hour here):
#   0 * * * * /usr/local/bin/sluicio-demo-reseed >> /var/log/sluicio-reseed.log 2>&1
#
# KEEP_TELEMETRY=1 skips the ClickHouse truncate (config-only reset).

set -euo pipefail

DEMO_DIR="${DEMO_DIR:-/var/lib/sluicio/demo}"
ENV_FILE="${ENV_FILE:-/etc/sluicio/sluicio.env}"
GOLDEN="$DEMO_DIR/golden.sql.gz"

if [[ ! -f "$GOLDEN" ]]; then
    echo "reseed: no golden snapshot at $GOLDEN — run snapshot.sh first" >&2
    exit 1
fi
if [[ ! -f "$ENV_FILE" ]]; then
    echo "reseed: missing $ENV_FILE" >&2
    exit 1
fi
set -a
# shellcheck disable=SC1090
source "$ENV_FILE"
set +a

# Container runtime: honor SLUICIO_RUNTIME (bootstrap.sh sets it), else
# auto-detect — hand-rolled hosts (e.g. Fedora + Podman) rarely set it.
RUNTIME="${SLUICIO_RUNTIME:-}"
if [[ -z "$RUNTIME" ]]; then
    if command -v podman >/dev/null 2>&1; then RUNTIME=podman
    elif command -v docker >/dev/null 2>&1; then RUNTIME=docker
    else
        echo "$(basename "$0"): neither podman nor docker on PATH" >&2
        exit 1
    fi
fi
# find_ctr SERVICE [PS_ARG...] prints the one running container of this
# stack's SERVICE. Containers are found by their compose labels, not by a name
# containing "postgres": a host can run several Sluicio stacks, and the
# first match by name may be another stack's. With SLUICIO_COMPOSE_PROJECT
# set (the compose project, e.g. "server" for a stack started from
# deploy/server) only that project counts; without it, more than one
# match is refused rather than guessed.
find_ctr() {
    local args=(ps --filter "label=com.docker.compose.service=$1" --format '{{.Names}}' "${@:2}")
    if [[ -n "${SLUICIO_COMPOSE_PROJECT:-}" ]]; then
        args+=(--filter "label=com.docker.compose.project=$SLUICIO_COMPOSE_PROJECT")
    fi
    local found n
    found="$("$RUNTIME" "${args[@]}")"
    n=$(printf '%s\n' "$found" | grep -c . || true)
    if (( n > 1 )); then
        echo "$(basename "$0"): $n $1 containers ($(printf '%s' "$found" | tr '\n' ' ')). Set SLUICIO_COMPOSE_PROJECT in $ENV_FILE to this stack's compose project." >&2
        return 1
    fi
    printf '%s' "$found"
}
PG="$(find_ctr postgres)"
CH="$(find_ctr clickhouse)"
# Stopped ones too: a cell-api that cannot start is what a reseed repairs.
API="$(find_ctr cell-api --all)"

if [[ -z "$PG" || -z "$API" ]]; then
    echo "reseed: postgres/cell-api containers not found — is the stack up?" >&2
    exit 1
fi

echo "reseed: $(date -u +%FT%TZ) stopping cell-api"
# Started again whatever happens below: a failed restore must not leave the
# demo without its API.
trap '"$RUNTIME" start "$API" >/dev/null' EXIT
"$RUNTIME" stop "$API" >/dev/null

echo "reseed: restoring golden control plane"
# Into an empty schema. The dump only drops the tables it has itself, so
# tables from a release newer than the snapshot stayed behind while the list
# of applied migrations went back, and cell-api then failed at start on a
# table that already existed. All or nothing, so an error keeps what was there.
{
    echo 'SET client_min_messages = warning; DROP SCHEMA public CASCADE; CREATE SCHEMA public;'
    gunzip -c "$GOLDEN"
} | "$RUNTIME" exec -i -e PGPASSWORD="$POSTGRES_PASSWORD" "$PG" \
    psql -q -U "$POSTGRES_USER" -d controlplane -v ON_ERROR_STOP=1 --single-transaction >/dev/null

if [[ "${KEEP_TELEMETRY:-0}" != 1 && -n "$CH" ]]; then
    echo "reseed: truncating telemetry (traces/logs/metrics)"
    for t in traces logs metrics; do
        "$RUNTIME" exec "$CH" clickhouse-client \
            --user "$CLICKHOUSE_USER" --password "$CLICKHOUSE_PASSWORD" \
            --query "TRUNCATE TABLE IF EXISTS telemetry.$t"
    done
fi

echo "reseed: starting cell-api"
trap - EXIT
"$RUNTIME" start "$API" >/dev/null
echo "reseed: done"
