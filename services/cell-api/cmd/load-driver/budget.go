// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//
// What each page read costs ClickHouse, and the nightly gate's budget for
// it (deploy/loadtest/gate-budget.json).
//
// cell-api tags every ClickHouse read of a request with its route pattern
// (system.query_log's log_comment, api.TagClickHouseQueries), so the bytes
// and CPU of a step's reads add up per route, and divided by the requests
// this program sent to that route they are the cost of one request. Bytes
// read are the gate's main measure: they do not move with a noisy
// neighbour on a shared runner, and they are exactly what a read that
// scans every span of its window inflates. Untagged reads are the
// background loops'.

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"strings"
	"time"
)

// routes maps each recorded endpoint to the route pattern cell-api tags
// its reads with.
var routes = func() map[string]string {
	m := map[string]string{
		"dashboard list":        routeOf(dashboardListPath),
		"dashboard stats batch": routeOf(statsPath),
		"metrics fields":        routeOf(metricFieldsPath),
		"metrics catalog":       routeOf(metricCatalogPath),
		"metrics chart":         routeOf(metricSeriesPath),
	}
	for _, list := range [][]pageRead{integrationPage, dashboardSide, shellPoll} {
		for _, r := range list {
			m[r.Label] = routeOf(r.Path)
		}
	}
	return m
}()

// routeOf is the ServeMux pattern a GET of the path template matches.
func routeOf(path string) string {
	path, _, _ = strings.Cut(path, "?")
	return "GET " + path
}

// readCost is what one endpoint's reads cost ClickHouse over a step.
type readCost struct {
	Endpoint string  `json:"endpoint"`
	Route    string  `json:"route"`
	Requests int     `json:"requests"`
	Queries  int     `json:"queries"`
	ReadMiB  float64 `json:"read_mib"`
	CPUms    float64 `json:"cpu_ms"`
	// Per request: the gate's measures.
	ReadMiBPerRequest float64 `json:"read_mib_per_request"`
	RowsPerRequest    float64 `json:"read_rows_per_request"`
	CPUmsPerRequest   float64 `json:"cpu_ms_per_request"`
}

// backgroundCost is the step's untagged reads: the background loops'.
type backgroundCost struct {
	Queries       int     `json:"queries"`
	ReadMiB       float64 `json:"read_mib"`
	CPUSeconds    float64 `json:"cpu_seconds"`
	ReadMiBPerMin float64 `json:"read_mib_per_minute"`
	// Steady leaves out the jobs that run every 15 minutes or on the hour
	// (facet pass, resource-attribute snapshot, hourly rollups): whether
	// a step of a few minutes catches one is luck, so a budget cannot
	// hold them.
	SteadyReadMiBPerMin float64 `json:"steady_read_mib_per_minute"`
}

type routeRow struct {
	Route   string  `json:"route"`
	Queries int     `json:"queries"`
	CPU     float64 `json:"cpu"`
	Bytes   float64 `json:"bytes"`
	Rows    float64 `json:"rows"`
}

// readCosts adds up the step's tagged reads per route and joins them to
// the requests sent, and the untagged ones as the background's.
func (c chClient) readCosts(ctx context.Context, from, to time.Time, eps []endpointStats) ([]readCost, backgroundCost, error) {
	window := fmt.Sprintf("event_time >= '%s' AND event_time < '%s' AND type = 'QueryFinish' AND %s", chTime(from), chTime(to), telemetryReads)
	var rows []routeRow
	err := c.query(ctx, fmt.Sprintf(`
		SELECT log_comment AS route, count() AS queries,
		       sum(ProfileEvents['UserTimeMicroseconds'] + ProfileEvents['SystemTimeMicroseconds']) / 1e3 AS cpu,
		       sum(read_bytes) AS bytes, sum(read_rows) AS rows
		FROM system.query_log WHERE %s AND log_comment != '' GROUP BY route`, window), &rows)
	if err != nil {
		return nil, backgroundCost{}, err
	}
	byRoute := map[string]routeRow{}
	for _, r := range rows {
		byRoute[r.Route] = r
	}
	var out []readCost
	for _, e := range eps {
		route, ok := routes[e.Endpoint]
		if !ok {
			continue
		}
		out = append(out, costOf(e.Endpoint, route, e.Count+e.Errors, byRoute[route]))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Endpoint < out[j].Endpoint })

	var lumpy []string
	for _, j := range jobClasses {
		if j.Name == "facet pass (15 min)" || j.Name == "resource-attribute snapshot (15 min)" || j.Name == "hourly rollups" {
			lumpy = append(lumpy, "("+j.Match+")")
		}
	}
	var bg []struct {
		Queries     int     `json:"queries"`
		Bytes       float64 `json:"bytes"`
		SteadyBytes float64 `json:"steady_bytes"`
		CPU         float64 `json:"cpu"`
	}
	err = c.query(ctx, fmt.Sprintf(`
		SELECT count() AS queries, sum(read_bytes) AS bytes,
		       sumIf(read_bytes, NOT (%s)) AS steady_bytes,
		       sum(ProfileEvents['UserTimeMicroseconds'] + ProfileEvents['SystemTimeMicroseconds']) / 1e6 AS cpu
		FROM system.query_log WHERE %s AND log_comment = ''`, strings.Join(lumpy, " OR "), window), &bg)
	var b backgroundCost
	if err == nil && len(bg) == 1 {
		mins := to.Sub(from).Minutes()
		b = backgroundCost{Queries: bg[0].Queries, ReadMiB: round1(bg[0].Bytes / (1 << 20)), CPUSeconds: round1(bg[0].CPU)}
		if mins > 0 {
			b.ReadMiBPerMin = round2(bg[0].Bytes / (1 << 20) / mins)
			b.SteadyReadMiBPerMin = round2(bg[0].SteadyBytes / (1 << 20) / mins)
		}
	}
	return out, b, err
}

func costOf(endpoint, route string, requests int, r routeRow) readCost {
	c := readCost{Endpoint: endpoint, Route: route, Requests: requests, Queries: r.Queries,
		ReadMiB: round2(r.Bytes / (1 << 20)), CPUms: round1(r.CPU)}
	if requests > 0 {
		c.ReadMiBPerRequest = round2(r.Bytes / (1 << 20) / float64(requests))
		c.RowsPerRequest = round1(r.Rows / float64(requests))
		c.CPUmsPerRequest = round1(r.CPU / float64(requests))
	}
	return c
}

func round2(x float64) float64 { return float64(int64(x*100+0.5)) / 100 }

// budget is the most one request of each endpoint may cost ClickHouse,
// and the background loops per minute. See deploy/loadtest/README.md
// for how it was measured.
type budget struct {
	Endpoints               map[string]endpointBudget `json:"endpoints"`
	BackgroundReadMiBPerMin float64                   `json:"background_steady_read_mib_per_minute"`
}

// endpointBudget is one request's most: bytes read, and CPU (0: not held).
type endpointBudget struct {
	ReadMiB float64 `json:"read_mib"`
	CPUms   float64 `json:"cpu_ms"`
}

func readBudget(path string) (*budget, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var b budget
	if err := json.Unmarshal(raw, &b); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return &b, nil
}

// budgetChecks holds each budgeted endpoint to its bytes and CPU per
// request. An endpoint the step never asked, or whose reads carry no tag,
// fails: a gate that measured nothing must not pass.
func budgetChecks(b *budget, costs []readCost, bg backgroundCost) []check {
	byEndpoint := map[string]readCost{}
	for _, c := range costs {
		byEndpoint[c.Endpoint] = c
	}
	names := make([]string, 0, len(b.Endpoints))
	for n := range b.Endpoints {
		names = append(names, n)
	}
	sort.Strings(names)
	var out []check
	for _, n := range names {
		lim := b.Endpoints[n]
		c, ok := byEndpoint[n]
		ck := check{Name: "reads: " + n, Limit: fmt.Sprintf("%.2f MiB, %.0f ms CPU per request", lim.ReadMiB, lim.CPUms)}
		switch {
		case !ok || c.Requests == 0:
			ck.Value, ck.Detail = "not asked", "the step sent no request to this endpoint"
		case c.Queries == 0:
			ck.Value, ck.Detail = fmt.Sprintf("%d requests, no tagged reads", c.Requests), "cell-api tagged none of its ClickHouse reads with "+c.Route
		default:
			ck.Value = fmt.Sprintf("%.2f MiB, %.0f ms CPU per request (%d requests, %d queries)", c.ReadMiBPerRequest, c.CPUmsPerRequest, c.Requests, c.Queries)
			ck.Pass = c.ReadMiBPerRequest <= lim.ReadMiB && (lim.CPUms <= 0 || c.CPUmsPerRequest <= lim.CPUms)
		}
		out = append(out, ck)
	}
	if b.BackgroundReadMiBPerMin > 0 {
		out = append(out, check{Name: "reads: background", Value: fmt.Sprintf("%.2f MiB a minute", bg.SteadyReadMiBPerMin),
			Limit: fmt.Sprintf("%.2f MiB a minute, 15-minute and hourly jobs left out", b.BackgroundReadMiBPerMin),
			Pass:  bg.SteadyReadMiBPerMin <= b.BackgroundReadMiBPerMin})
	}
	return out
}
