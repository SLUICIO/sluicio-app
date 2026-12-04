// SPDX-License-Identifier: FSL-1.1-Apache-2.0

package store

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	imclickhouse "github.com/sluicio/sluicio-app/pkg/clickhouse"
)

// openErrorStatsTTL is how long one scan for open errors answers every
// reader. The scan covers weeks of spans and reads every one of them,
// and every page that shows status asks for it on each refresh, so ten
// open tabs ran it ten times every ten seconds. A new error shows at
// most this much later; an acknowledgement is unaffected, because it is
// read from Postgres after the scan.
const openErrorStatsTTL = 15 * time.Second

type errorStatsEntry struct {
	mu    sync.Mutex
	at    time.Time
	stats []ServiceErrorStat
}

type errorStatsCache struct {
	mu      sync.Mutex
	entries map[string]*errorStatsEntry
}

// get answers from a scan younger than the TTL, or runs read once while
// the other askers for the same key wait for its answer. A failed read
// is not kept.
func (c *errorStatsCache) get(key string, now func() time.Time, read func() ([]ServiceErrorStat, error)) ([]ServiceErrorStat, error) {
	c.mu.Lock()
	if c.entries == nil {
		c.entries = map[string]*errorStatsEntry{}
	}
	e, ok := c.entries[key]
	if !ok {
		// Keys follow organizations, environments and integrations; drop
		// the stale ones so the map does not grow with every one ever asked.
		for k, old := range c.entries {
			if old.mu.TryLock() {
				stale := now().Sub(old.at) >= openErrorStatsTTL
				old.mu.Unlock()
				if stale {
					delete(c.entries, k)
				}
			}
		}
		e = &errorStatsEntry{}
		c.entries[key] = e
	}
	c.mu.Unlock()

	e.mu.Lock()
	defer e.mu.Unlock()
	if !e.at.IsZero() && now().Sub(e.at) < openErrorStatsTTL {
		return append([]ServiceErrorStat(nil), e.stats...), nil
	}
	stats, err := read()
	if err != nil {
		return nil, err
	}
	e.stats, e.at = stats, now()
	return append([]ServiceErrorStat(nil), stats...), nil
}

// RecentErrorTraceStats is ErrorTraceStatsByService over the last
// lookback, shared for a few seconds by every reader with the same
// telemetry filter (organization and environments).
func (s *Store) RecentErrorTraceStats(ctx context.Context, lookback time.Duration) ([]ServiceErrorStat, error) {
	key := fmt.Sprintf("all|%s|%s", lookback, imclickhouse.TableFilterKey(ctx))
	return s.errorStats.get(key, time.Now, func() ([]ServiceErrorStat, error) {
		to := time.Now().UTC()
		return s.ErrorTraceStatsByService(ctx, to.Add(-lookback), to)
	})
}

// RecentErrorTraceStatsScoped is ErrorTraceStatsScoped over the last
// lookback, shared the same way by readers of the same slice.
func (s *Store) RecentErrorTraceStatsScoped(ctx context.Context, services []string, lookback time.Duration, groups [][]LogAttrFilter) ([]ServiceErrorStat, error) {
	if len(services) == 0 {
		return nil, nil
	}
	key := fmt.Sprintf("scoped|%s|%s|%q|%#v", lookback, imclickhouse.TableFilterKey(ctx), strings.Join(services, "\x00"), groups)
	return s.errorStats.get(key, time.Now, func() ([]ServiceErrorStat, error) {
		to := time.Now().UTC()
		return s.ErrorTraceStatsScoped(ctx, services, to.Add(-lookback), to, groups)
	})
}
