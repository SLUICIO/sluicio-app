// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//
// What one simulated user does: the dashboard open in one tab and an
// integration's page in another, each read the way the frontend reads
// them (frontend/src/pages/Health.tsx and the integration page, recorded
// from a browser against a cell), refreshed every ten seconds.
//
// The dashboard reads the names from Postgres, then the numbers a batch
// of ten integrations at a time, one batch after another, and waits ten
// seconds after a pass ends before the next (lib/integrationStats.ts).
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

// integrationPage is the integration overview's reads, in the order the
// browser sends them.
var integrationPage = []pageRead{
	{"integration", "/api/v1/integrations/{id}?range={range}{env}", true},
	{"integration environments", "/api/v1/integrations/{id}/environments?range={range}", false},
	{"integration flow", "/api/v1/integrations/{id}/flow?range={range}{env}", true},
	{"integration error-breakdown", "/api/v1/integrations/{id}/error-breakdown?range={range}{env}", true},
	{"integration completion-counts", "/api/v1/integrations/{id}/completion-counts?range={range}{env}", true},
	{"integration completion-rules", "/api/v1/integrations/{id}/completion-rules", false},
}

const (
	statsBatch   = 10
	refreshEvery = 10 * time.Second
	switchEvery  = time.Minute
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

// user is one simulated person.
type user struct {
	n      int
	c      *apiClient
	window string
	envs   []string
	ids    []string // the integrations their page cycles through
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
		err := u.c.timed(ctx, "dashboard list", fill("/api/v1/integrations?range={range}&stats=defer{env}", "", u.window, u.envs), &list)
		if err == nil && list.StatsPending {
			ids := make([]string, len(list.Integrations))
			for i, in := range list.Integrations {
				ids[i] = in.ID
			}
			for _, b := range batches(ids, statsBatch) {
				path := fill("/api/v1/integrations/stats?ids="+url.QueryEscape(strings.Join(b, ","))+"&range={range}&series=1{env}", "", u.window, u.envs)
				if u.c.timed(ctx, "dashboard stats batch", path, nil) == context.Canceled {
					return
				}
			}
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
					_ = u.c.timed(ctx, r.Label, fill(r.Path, id, u.window, u.envs), nil)
				}(r)
			}
			wg.Wait()
			if ctx.Err() != nil {
				return
			}
			if first {
				u.c.rec.add("integration page load", time.Since(start), 200, nil)
			}
			first = false
			if !sleep(ctx, refreshEvery) {
				return
			}
		}
	}
}
