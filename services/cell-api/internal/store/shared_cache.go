// SPDX-License-Identifier: FSL-1.1-Apache-2.0

package store

import (
	"maps"
	"sync"
	"time"
)

// sharedCache keeps the answers of reads that pages repeat on every
// refresh, as servicesCache and sliceStatCache do for theirs: one answer
// per key until its TTL. The zero value is ready to use. Answers are
// stored and handed out through clone, so a reader cannot change what the
// next one gets.
type sharedCache[V any] struct {
	mu      sync.Mutex
	entries map[string]sharedEntry[V]
}

type sharedEntry[V any] struct {
	at  time.Time
	ttl time.Duration
	v   V
}

func (c *sharedCache[V]) lookup(key string, now time.Time, clone func(V) V) (V, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.entries[key]
	if !ok || now.Sub(e.at) >= e.ttl {
		var zero V
		return zero, false
	}
	return clone(e.v), true
}

func (c *sharedCache[V]) store(key string, v V, ttl time.Duration, now time.Time, clone func(V) V) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.entries == nil {
		c.entries = map[string]sharedEntry[V]{}
	}
	if len(c.entries) > 256 {
		for k, e := range c.entries {
			if now.Sub(e.at) >= e.ttl {
				delete(c.entries, k)
			}
		}
	}
	c.entries[key] = sharedEntry[V]{at: now, ttl: ttl, v: clone(v)}
}

func cloneEdgeRows(rows []ServiceEdgeRow) []ServiceEdgeRow {
	return append([]ServiceEdgeRow(nil), rows...)
}

func cloneAttrKeys(rows []AttributeKeysRow) []AttributeKeysRow {
	return append([]AttributeKeysRow(nil), rows...)
}

func cloneEnvStats(m map[string]SliceStat) map[string]SliceStat { return maps.Clone(m) }

func cloneEnvVolumes(m map[string][]EnvironmentVolume) map[string][]EnvironmentVolume {
	out := make(map[string][]EnvironmentVolume, len(m))
	for k, v := range m {
		out[k] = append([]EnvironmentVolume(nil), v...)
	}
	return out
}
