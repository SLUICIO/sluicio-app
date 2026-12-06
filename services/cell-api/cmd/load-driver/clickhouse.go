// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//
// What ClickHouse spent during a step, read from its own bookkeeping over
// HTTP: the server-wide CPU counters before and after (system.events,
// which include merges and inserts), and per query from
// system.query_log, grouped by normalized_query_hash so the queries that
// cost the most are named.

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

type chClient struct {
	base string
	http *http.Client
}

func (c chClient) query(ctx context.Context, q string, out any) error {
	u := c.base + "/?default_format=JSON&database=system&output_format_json_quote_64bit_integers=0"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u, strings.NewReader(q))
	if err != nil {
		return err
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("clickhouse: %s: %s", resp.Status, strings.TrimSpace(string(body)))
	}
	if out == nil {
		return nil
	}
	var env struct {
		Data json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(body, &env); err != nil {
		return err
	}
	return json.Unmarshal(env.Data, out)
}

func (c chClient) exec(ctx context.Context, q string) error { return c.query(ctx, q, nil) }

// serverCPU is the server's cumulative CPU time in seconds, user and
// system, every thread: queries, merges, inserts.
func (c chClient) serverCPU(ctx context.Context) (float64, error) {
	var rows []struct {
		V float64 `json:"v"`
	}
	err := c.query(ctx, `SELECT sumIf(value, event IN ('UserTimeMicroseconds','SystemTimeMicroseconds')) / 1e6 AS v FROM system.events`, &rows)
	if err != nil || len(rows) == 0 {
		return 0, err
	}
	return rows[0].V, nil
}

// stepCost is ClickHouse's side of a step.
type stepCost struct {
	ServerCPUSeconds float64     `json:"server_cpu_seconds"`
	Queries          int         `json:"queries"`
	Failed           int         `json:"failed"`
	QueryCPUSeconds  float64     `json:"query_cpu_seconds"`
	ReadBytes        float64     `json:"read_bytes"`
	ReadRows         float64     `json:"read_rows"`
	QuerySeconds     float64     `json:"query_seconds"`
	PeakMemory       float64     `json:"peak_memory_bytes"`
	Top              []queryCost `json:"top"`
	FailedSamples    []string    `json:"failed_samples,omitempty"`
}

type queryCost struct {
	Hash       string  `json:"hash"`
	Count      int     `json:"count"`
	CPUSeconds float64 `json:"cpu_seconds"`
	CPUShare   float64 `json:"cpu_share"`
	ReadBytes  float64 `json:"read_bytes"`
	ReadRows   float64 `json:"read_rows"`
	P50ms      float64 `json:"p50_ms"`
	P95ms      float64 `json:"p95_ms"`
	MaxMemory  float64 `json:"max_memory_bytes"`
	Sample     string  `json:"sample"`
}

func chTime(t time.Time) string { return t.UTC().Format("2006-01-02 15:04:05") }

// telemetryReads keeps the query log to reads of the telemetry tables,
// and the hourly rollups' INSERT ... SELECT, which is a read too, so this
// program's own bookkeeping queries and ingest's inserts are left out.
const telemetryReads = `(query_kind = 'Select' OR (query_kind = 'Insert' AND position(query, 'integration_hourly') > 0)) AND has(databases, 'telemetry') AND query NOT LIKE '%system.query_log%'`

func (c chClient) cost(ctx context.Context, from, to time.Time) (stepCost, error) {
	var sc stepCost
	if err := c.exec(ctx, "SYSTEM FLUSH LOGS"); err != nil {
		return sc, err
	}
	window := fmt.Sprintf("event_time >= '%s' AND event_time < '%s'", chTime(from), chTime(to))
	var totals []struct {
		Queries   int     `json:"queries"`
		Failed    int     `json:"failed"`
		CPU       float64 `json:"cpu"`
		ReadBytes float64 `json:"read_bytes"`
		ReadRows  float64 `json:"read_rows"`
		Seconds   float64 `json:"seconds"`
		Peak      float64 `json:"peak"`
	}
	err := c.query(ctx, fmt.Sprintf(`
		SELECT countIf(type = 'QueryFinish') AS queries,
		       countIf(type IN ('ExceptionBeforeStart','ExceptionWhileProcessing')) AS failed,
		       sum(ProfileEvents['UserTimeMicroseconds'] + ProfileEvents['SystemTimeMicroseconds']) / 1e6 AS cpu,
		       sum(read_bytes) AS read_bytes, sum(read_rows) AS read_rows,
		       sum(query_duration_ms) / 1e3 AS seconds, max(memory_usage) AS peak
		FROM system.query_log
		WHERE %s AND type != 'QueryStart' AND %s`, window, telemetryReads), &totals)
	if err != nil {
		return sc, err
	}
	if len(totals) > 0 {
		t := totals[0]
		sc.Queries, sc.Failed, sc.QueryCPUSeconds = t.Queries, t.Failed, t.CPU
		sc.ReadBytes, sc.ReadRows, sc.QuerySeconds, sc.PeakMemory = t.ReadBytes, t.ReadRows, t.Seconds, t.Peak
	}
	err = c.query(ctx, fmt.Sprintf(`
		SELECT toString(normalized_query_hash) AS hash, count() AS count,
		       sum(ProfileEvents['UserTimeMicroseconds'] + ProfileEvents['SystemTimeMicroseconds']) / 1e6 AS cpu_seconds,
		       sum(read_bytes) AS read_bytes, sum(read_rows) AS read_rows,
		       quantile(0.5)(query_duration_ms) AS p50_ms, quantile(0.95)(query_duration_ms) AS p95_ms,
		       max(memory_usage) AS max_memory_bytes,
		       substring(replaceRegexpAll(any(query), '\\s+', ' '), 1, 400) AS sample
		FROM system.query_log
		WHERE %s AND type = 'QueryFinish' AND %s
		GROUP BY normalized_query_hash
		ORDER BY cpu_seconds DESC
		LIMIT 12`, window, telemetryReads), &sc.Top)
	if err != nil {
		return sc, err
	}
	for i := range sc.Top {
		if sc.QueryCPUSeconds > 0 {
			sc.Top[i].CPUShare = round1(100 * sc.Top[i].CPUSeconds / sc.QueryCPUSeconds)
		}
	}
	var failed []struct {
		S string `json:"s"`
	}
	_ = c.query(ctx, fmt.Sprintf(`
		SELECT concat(toString(exception_code), ': ', substring(exception, 1, 200), ' | ', substring(replaceRegexpAll(query, '\\s+', ' '), 1, 200)) AS s
		FROM system.query_log
		WHERE %s AND type IN ('ExceptionBeforeStart','ExceptionWhileProcessing') AND %s
		LIMIT 5`, window, telemetryReads), &failed)
	for _, f := range failed {
		sc.FailedSamples = append(sc.FailedSamples, f.S)
	}
	return sc, nil
}

// pendingMutations counts unfinished mutations on the telemetry tables,
// such as the environment columns a new key recomputes.
func (c chClient) pendingMutations(ctx context.Context) (int, error) {
	var rows []struct {
		N int `json:"n"`
	}
	err := c.query(ctx, `SELECT count() AS n FROM system.mutations WHERE database = 'telemetry' AND NOT is_done`, &rows)
	if err != nil || len(rows) == 0 {
		return 0, err
	}
	return rows[0].N, nil
}

// tracesTTL is the traces table's TTL clause as the server reports it.
func (c chClient) tracesTTL(ctx context.Context) (string, error) {
	var rows []struct {
		E string `json:"e"`
	}
	err := c.query(ctx, `SELECT extract(engine_full, 'TTL [^S]*') AS e FROM system.tables WHERE database = 'telemetry' AND name = 'traces'`, &rows)
	if err != nil || len(rows) == 0 {
		return "", err
	}
	return rows[0].E, nil
}

// volume is what the estate holds now.
type volume struct {
	Spans      uint64  `json:"spans"`
	Logs       uint64  `json:"logs"`
	Metrics    uint64  `json:"metrics"`
	DiskBytes  uint64  `json:"disk_bytes"`
	Parts      uint64  `json:"active_parts"`
	SpansPerHr float64 `json:"spans_last_hour"`
}

func (c chClient) volume(ctx context.Context) (volume, error) {
	var rows []volume
	err := c.query(ctx, `
		SELECT
		  (SELECT count() FROM telemetry.traces) AS spans,
		  (SELECT count() FROM telemetry.logs) AS logs,
		  (SELECT count() FROM telemetry.metrics) AS metrics,
		  (SELECT sum(bytes_on_disk) FROM system.parts WHERE database = 'telemetry' AND active) AS disk_bytes,
		  (SELECT count() FROM system.parts WHERE database = 'telemetry' AND active) AS active_parts,
		  (SELECT count() FROM telemetry.traces WHERE Timestamp > now() - INTERVAL 1 HOUR) AS spans_last_hour`, &rows)
	if err != nil || len(rows) == 0 {
		return volume{}, err
	}
	return rows[0], nil
}

func newCH(base string) chClient {
	if _, err := url.Parse(base); err != nil {
		base = "http://127.0.0.1:18123"
	}
	return chClient{base: strings.TrimRight(base, "/"), http: &http.Client{Timeout: 2 * time.Minute}}
}
