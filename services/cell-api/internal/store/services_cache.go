// SPDX-License-Identifier: FSL-1.1-Apache-2.0

package store

import (
	"fmt"
	"strings"
	"sync"
	"time"
)

// servicesCache shares one ListServicesIn read between every reader of
// the same window length, environments and table filter, for
// sharedReadTTL of the window.
//
// The services list counts every service's traces over the window, and
// about ten handlers read it: the dashboard and integration list on every
// refresh, the integration page, the flow graph, the pickers. At 40M
// stored spans on a 2-CPU ClickHouse it was the costliest read the pages
// made (24 CPU s every five minutes over 672 reads); five people with the
// dashboard open asked for the same answer several times a refresh.
type servicesCache struct {
	mu      sync.Mutex
	entries map[string]servicesEntry
}

type servicesEntry struct {
	at   time.Time
	ttl  time.Duration
	rows []ServiceRow
}

func servicesKey(filter string, from, to time.Time, envs []string) string {
	return fmt.Sprintf("%s|%s|%q", filter, to.Sub(from).Round(time.Second), strings.Join(envs, "\x00"))
}

func (c *servicesCache) lookup(key string, now time.Time) ([]ServiceRow, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.entries[key]
	if !ok || now.Sub(e.at) >= e.ttl {
		return nil, false
	}
	return append([]ServiceRow(nil), e.rows...), true
}

func (c *servicesCache) store(key string, rows []ServiceRow, ttl time.Duration, now time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.entries == nil {
		c.entries = map[string]servicesEntry{}
	}
	if len(c.entries) > 64 {
		for k, e := range c.entries {
			if now.Sub(e.at) >= e.ttl {
				delete(c.entries, k)
			}
		}
	}
	c.entries[key] = servicesEntry{at: now, ttl: ttl, rows: append([]ServiceRow(nil), rows...)}
}
