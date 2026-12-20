// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//
// What one simulated user does: the dashboard open in one tab and an
// integration's page in another, each read the way the frontend reads
// them (frontend/src/pages/Health.tsx and the integration page, recorded
// from a browser against a cell), refreshed every ten seconds, and the
// app shell of each tab polling once a minute.
//
// The dashboard reads the names from Postgres, then the numbers a batch
// of ten integrations at a time with up to three batches in flight, and
// waits ten seconds after a pass ends before the next
// (lib/integrationStats.ts, STATS_BATCH and STATS_CONCURRENCY).
// The integration page loads its reads side by side, as a browser does,
// refreshes the ones that auto-refresh every ten seconds, and moves to
// another integration every minute, so a run reads every kind of
// integration rather than the one a user happened to open.

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"strings"
	"sync"
	"time"
)

// pageRead is one request of a page: a label to record it under and its
// path, with {id}, {range} and {env} filled in per request.
type pageRead struct {
	Label string
	Path  string
	// Refresh: read again on every auto-refresh, not only on load.
	Refresh bool
}

// integrationPage is the integration overview's reads, as a browser sends
// them on opening the page; the ones marked Refresh it reads again every
// ten seconds. environments asks for every environment (an explicit empty
// env=) to fill the picker.
var integrationPage = []pageRead{
	{"integration", "/api/v1/integrations/{id}?range={range}{env}", true},
	{"integration flow", "/api/v1/integrations/{id}/flow?range={range}{env}", true},
	{"integration completion-firings", "/api/v1/integrations/{id}/completion-firings?range={range}{env}", true},
	{"integration traffic", "/api/v1/integrations/{id}/traffic?range={range}{env}", false},
	{"integration error-breakdown", "/api/v1/integrations/{id}/error-breakdown?range={range}{env}", false},
	{"integration environments", "/api/v1/integrations/{id}/environments?range={range}&env=", false},
	{"tags", "/api/v1/tags", false},
}

// dashboardSide is read beside the dashboard's list on every pass.
var dashboardSide = []pageRead{
	{"dashboard services", "/api/v1/services?range={range}", true},
	{"dashboard systems", "/api/v1/systems", true},
}

// shellPoll is what the app shell of every open tab reads once a minute:
// the failing-check pill and the pending proposals
// (components/AppShell.tsx).
var shellPoll = []pageRead{
	{"shell errors", "/api/v1/errors?range=1h", true},
	{"shell proposals", "/api/v1/proposals?state=pending", true},
}

// The dashboard's and the Metrics tab's own reads, outside the lists
// above.
const (
	dashboardListPath = "/api/v1/integrations?range={range}&stats=defer{env}"
	statsPath         = "/api/v1/integrations/stats?ids={ids}&range={range}&series=1{env}"
	metricFieldsPath  = "/api/v1/metric-fields?range={range}&integration={integration}"
	metricCatalogPath = "/api/v1/metric-catalog?range={range}&integration={integration}&limit=100"
	metricSeriesPath  = "/api/v1/metric-series?metric={metric}&range={range}"
)

const (
	statsBatch       = 10
	statsConcurrency = 3
	refreshEvery     = 10 * time.Second
	switchEvery      = time.Minute
	shellEvery       = time.Minute
)

// fill puts an integration id, the window and the environments into a
// path. env is appended as repeated &env= parameters, as the frontend's
// client does; none reads every environment.
func fill(path, id, window string, envs []string) string {
	var e strings.Builder
	for _, v := range envs {
		e.WriteString("&env=" + url.QueryEscape(v))
	}
	return strings.NewReplacer("{id}", id, "{range}", url.QueryEscape(window), "{env}", e.String()).Replace(path)
}

// batches splits ids into the stats requests the dashboard sends.
func batches(ids []string, n int) [][]string {
	var out [][]string
	for i := 0; i < len(ids); i += n {
		j := i + n
		if j > len(ids) {
			j = len(ids)
		}
		out = append(out, ids[i:j])
	}
	return out
}

// apiClient is one signed-in user.
type apiClient struct {
	base string
	http *http.Client
	rec  *recorder
}

func newClient(base string, rec *recorder) *apiClient {
	jar, _ := cookiejar.New(nil)
	return &apiClient{base: strings.TrimRight(base, "/"), rec: rec, http: &http.Client{Jar: jar, Timeout: 2 * time.Minute}}
}

func (c *apiClient) do(ctx context.Context, method, path string, body any, out any) (int, error) {
	var r io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return 0, err
		}
		r = strings.NewReader(string(b))
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, r)
	if err != nil {
		return 0, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	if resp.StatusCode >= 400 {
		return resp.StatusCode, fmt.Errorf("%s %s: %s: %s", method, path, resp.Status, strings.TrimSpace(string(b)))
	}
	if out != nil {
		if err := json.Unmarshal(b, out); err != nil {
			return resp.StatusCode, fmt.Errorf("%s %s: %w", method, path, err)
		}
	}
	return resp.StatusCode, nil
}

func (c *apiClient) login(ctx context.Context, email, password string) error {
	_, err := c.do(ctx, http.MethodPost, "/api/v1/auth/login", map[string]string{"email": email, "password": password}, nil)
	return err
}

// timed is a recorded GET. Cancellation at the end of a run is not an
// error of the cell and is not recorded.
func (c *apiClient) timed(ctx context.Context, label, path string, out any) error {
	start := time.Now()
	status, err := c.do(ctx, http.MethodGet, path, nil, out)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	c.rec.add(label, time.Since(start), status, err)
	return err
}

// timedPost is timed for a POST with a JSON body.
func (c *apiClient) timedPost(ctx context.Context, label, path string, body, out any) error {
	start := time.Now()
	status, err := c.do(ctx, http.MethodPost, path, body, out)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	c.rec.add(label, time.Since(start), status, err)
	return err
}

// user is one simulated person.
type user struct {
	n      int
	c      *apiClient
	window string
	// dashWindow is the dashboard's own range; a dashboard can be set to
	// a day or a week while a page reads the last hour.
	dashWindow string
	// dashEnvs are the dashboard's environments (its own setting, all by
	// default), pageEnvs the integration page's (production by default:
	// a page opens on the production environments).
	dashEnvs []string
	pageEnvs []string
	ids      []string // the integrations their page cycles through
	names    map[string]string
	// metricsTab: on moving to an integration, also open its Metrics tab
	// (the catalog and the fields, then the first metric's chart).
	metricsTab bool
	// tabs: on moving to an integration, also open its Messages, Logs
	// and Errors tabs, one after another as a person clicking through.
	tabs bool
}

func sleep(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

// dashboard runs the dashboard tab until ctx ends. A whole pass, names
// to the last batch, is recorded as "dashboard pass": how long until
// every card has its numbers.
func (u *user) dashboard(ctx context.Context) {
	for ctx.Err() == nil {
		start := time.Now()
		var list struct {
			Integrations []struct {
				ID string `json:"id"`
			} `json:"integrations"`
			StatsPending bool `json:"stats_pending"`
		}
		var wg sync.WaitGroup
		for _, r := range dashboardSide {
			wg.Add(1)
			go func(r pageRead) {
				defer wg.Done()
				_ = u.c.timed(ctx, r.Label, fill(r.Path, "", u.dashWindow, nil), nil)
			}(r)
		}
		err := u.c.timed(ctx, "dashboard list", fill(dashboardListPath, "", u.dashWindow, u.dashEnvs), &list)
		wg.Wait()
		if err == nil && list.StatsPending {
			ids := make([]string, len(list.Integrations))
			for i, in := range list.Integrations {
				ids[i] = in.ID
			}
			u.statsPass(ctx, batches(ids, statsBatch))
		}
		if ctx.Err() != nil {
			return
		}
		if err == nil {
			u.c.rec.add("dashboard pass", time.Since(start), 200, nil)
		}
		if !sleep(ctx, refreshEvery) {
			return
		}
	}
}

// statsPass asks for the batches in order, statsConcurrency at a time,
// as fillStatsInBatches does: each of a few workers takes the next batch
// when its last one answers.
func (u *user) statsPass(ctx context.Context, bs [][]string) {
	var mu sync.Mutex
	next := 0
	var wg sync.WaitGroup
	for w := 0; w < min(statsConcurrency, len(bs)); w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for ctx.Err() == nil {
				mu.Lock()
				if next >= len(bs) {
					mu.Unlock()
					return
				}
				b := bs[next]
				next++
				mu.Unlock()
				path := fill(strings.Replace(statsPath, "{ids}", url.QueryEscape(strings.Join(b, ",")), 1), "", u.dashWindow, u.dashEnvs)
				_ = u.c.timed(ctx, "dashboard stats batch", path, nil)
			}
		}()
	}
	wg.Wait()
}

// page runs the integration tab until ctx ends.
func (u *user) page(ctx context.Context) {
	for i := 0; ctx.Err() == nil; i++ {
		id := u.ids[(u.n*7+i)%len(u.ids)]
		opened := time.Now()
		first := true
		for ctx.Err() == nil && time.Since(opened) < switchEvery {
			start := time.Now()
			var wg sync.WaitGroup
			for _, r := range integrationPage {
				if !first && !r.Refresh {
					continue
				}
				wg.Add(1)
				go func(r pageRead) {
					defer wg.Done()
					_ = u.c.timed(ctx, r.Label, fill(r.Path, id, u.window, u.pageEnvs), nil)
				}(r)
			}
			wg.Wait()
			if ctx.Err() != nil {
				return
			}
			if first {
				u.c.rec.add("integration page load", time.Since(start), 200, nil)
				if u.metricsTab {
					u.metrics(ctx, u.names[id])
				}
				if u.tabs {
					u.openTabs(ctx, u.names[id])
				}
			}
			first = false
			if !sleep(ctx, refreshEvery) {
				return
			}
		}
	}
}

// metrics opens an integration's Metrics tab as the browser does
// (components/metrics/MetricsExplorer.tsx): the catalog beside the fields,
// then the chart of the first metric listed.
func (u *user) metrics(ctx context.Context, integration string) {
	start := time.Now()
	q := url.QueryEscape(integration)
	var catalog struct {
		Metrics []struct {
			Name string `json:"name"`
		} `json:"metrics"`
	}
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		_ = u.c.timed(ctx, "metrics fields", fill(strings.Replace(metricFieldsPath, "{integration}", q, 1), "", u.window, nil), nil)
	}()
	err := u.c.timed(ctx, "metrics catalog", fill(strings.Replace(metricCatalogPath, "{integration}", q, 1), "", u.window, nil), &catalog)
	wg.Wait()
	if err == nil && len(catalog.Metrics) > 0 {
		_ = u.c.timed(ctx, "metrics chart", fill(strings.Replace(metricSeriesPath, "{metric}", url.QueryEscape(catalog.Metrics[0].Name), 1), "", u.window, nil), nil)
	}
	if ctx.Err() == nil {
		u.c.rec.add("metrics tab", time.Since(start), 200, nil)
	}
}

// openTabs opens an integration's Messages, Logs and Errors tabs as the
// browser does: the message search (pages/IntegrationMessages.tsx, a page
// of 100), the log list beside its volume chart (components/logs/
// LogsView.tsx), and the Errors tab's message search for the failed ones
// (pages/IntegrationErrors.tsx).
func (u *user) openTabs(ctx context.Context, integration string) {
	search := map[string]any{
		"range":   u.window,
		"filters": []map[string]string{{"field": "integration", "op": "is", "value": integration}},
		"limit":   100,
	}
	start := time.Now()
	_ = u.c.timedPost(ctx, "messages search", "/api/v1/messages/search", search, nil)
	if ctx.Err() != nil {
		return
	}
	u.c.rec.add("messages tab", time.Since(start), 200, nil)

	start = time.Now()
	q := url.QueryEscape(integration)
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		_ = u.c.timed(ctx, "logs volume", fill("/api/v1/logs/volume?range={range}&integration="+q+"&buckets=60", "", u.window, nil), nil)
	}()
	_ = u.c.timed(ctx, "logs list", fill("/api/v1/logs?range={range}&integration="+q+"&limit=100", "", u.window, nil), nil)
	wg.Wait()
	if ctx.Err() != nil {
		return
	}
	u.c.rec.add("logs tab", time.Since(start), 200, nil)

	start = time.Now()
	_ = u.c.timedPost(ctx, "errors search", "/api/v1/messages/search", search, nil)
	if ctx.Err() == nil {
		u.c.rec.add("errors tab", time.Since(start), 200, nil)
	}
}

// shell runs one tab's app shell poll until ctx ends.
func (u *user) shell(ctx context.Context) {
	for ctx.Err() == nil {
		for _, r := range shellPoll {
			_ = u.c.timed(ctx, r.Label, r.Path, nil)
		}
		if !sleep(ctx, shellEvery) {
			return
		}
	}
}
