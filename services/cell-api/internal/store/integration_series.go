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

// SeriesStat is one integration's dashboard card numbers over a window:
// distinct traces per bucket for the sparkline, and the span duration p95.
type SeriesStat struct {
	Series  []int
	P95Ms   float64
	Samples uint64 // spans behind P95Ms; 0 means no span was timed
}

// seriesTTL is how long one read of a card's sparkline and p95 answers
// every reader of the same integration, window and environment. Every open
// dashboard asked for every card's numbers every ten seconds; five people
// looking at the same cards now cost one read.
const seriesTTL = 15 * time.Second

type seriesEntry struct {
	at   time.Time
	stat SeriesStat
}

type seriesCache struct {
	mu      sync.Mutex
	entries map[string]seriesEntry
}

func (c *seriesCache) lookup(key string, now time.Time) (SeriesStat, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.entries[key]
	if !ok || now.Sub(e.at) >= seriesTTL {
		return SeriesStat{}, false
	}
	return SeriesStat{Series: append([]int(nil), e.stat.Series...), P95Ms: e.stat.P95Ms, Samples: e.stat.Samples}, true
}

func (c *seriesCache) store(key string, stat SeriesStat, now time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.entries == nil {
		c.entries = map[string]seriesEntry{}
	}
	// Keys follow integrations, windows and environments: drop the stale
	// ones as new ones arrive so the map does not keep every one ever read.
	if len(c.entries) > 256 {
		for k, e := range c.entries {
			if now.Sub(e.at) >= seriesTTL {
				delete(c.entries, k)
			}
		}
	}
	c.entries[key] = seriesEntry{at: now, stat: stat}
}

// seriesBuckets lays buckets evenly over [from, to]: their width, and the
// start of the first, aligned to whole widths from the epoch the way
// toStartOfInterval aligns them.
func seriesBuckets(from, to time.Time, buckets int) (step, start int64) {
	total := int64(to.Sub(from).Seconds())
	step = total / int64(buckets)
	if step < 1 {
		step = 1
	}
	return step, from.Unix() - from.Unix()%step
}

// The p95 is a t-digest: quantile() samples at random, so the same card
// drew a different p95 on every refresh, by a factor of three on a skewed
// slice in the dev data.
//
// IntegrationSeries reads the sparkline and p95 of many integrations' slices
// in one query, one aggregation pass per slice, answering from the shared
// read where another reader asked within seriesTTL. A slice without services
// gets a zero series. The series has buckets entries; traffic past the last
// whole bucket counts in the last one.
func (s *Store) IntegrationSeries(ctx context.Context, slices []IntegrationSlice, from, to time.Time, buckets int) (map[string]SeriesStat, error) {
	if buckets <= 0 {
		buckets = 24
	}
	out := make(map[string]SeriesStat, len(slices))
	now := time.Now()
	window := to.Sub(from).Round(time.Second)
	keyOf := func(sl IntegrationSlice) string {
		return fmt.Sprintf("%s|%s|%d|%s|%q|%s", imclickhouse.TableFilterKey(ctx), window, buckets, sl.Key, strings.Join(sl.Services, "\x00"), groupsKey(sl.Groups))
	}
	var todo []IntegrationSlice
	for _, sl := range slices {
		if len(sl.Services) == 0 {
			out[sl.Key] = SeriesStat{Series: make([]int, buckets)}
			continue
		}
		if st, ok := s.series.lookup(keyOf(sl), now); ok {
			out[sl.Key] = st
			continue
		}
		todo = append(todo, sl)
	}
	if len(todo) == 0 {
		return out, nil
	}

	step, start := seriesBuckets(from, to, buckets)
	// Whole buckets up to and past to, so traffic between the last full
	// bucket and to is read; everything past the last is folded into it.
	n := (to.Unix() + 1 - start + step - 1) / step
	if n < int64(buckets) {
		n = int64(buckets)
	}
	end := start + step*n
	branches := make([]string, 0, len(todo))
	var args []any
	for _, sl := range todo {
		in := strings.TrimSuffix(strings.Repeat("?,", len(sl.Services)), ",")
		sliceSQL, sliceArgs := checkSliceClause(sl.Groups, from, to)
		branches = append(branches, fmt.Sprintf(`
		SELECT toString(?) AS k,
		       quantileTDigest(0.95)(DurationNs) / 1e6 AS p95,
		       toUInt64(count()) AS samples,
		       uniqExactResample(%d, %d, %d)(TraceId, toUInt64(toUnixTimestamp(Timestamp))) AS series
		FROM traces
		WHERE Timestamp >= ? AND Timestamp <= ? AND ServiceName IN (%s)%s`, start, end, step, in, sliceSQL))
		args = append(args, sl.Key, from, to)
		for _, n := range sl.Services {
			args = append(args, n)
		}
		args = append(args, sliceArgs...)
	}
	rows, err := s.conn.Query(ctx, strings.Join(branches, "\n\t\tUNION ALL"), args...)
	if err != nil {
		return nil, fmt.Errorf("integration series: %w", err)
	}
	defer rows.Close()
	read := map[string]SeriesStat{}
	for rows.Next() {
		var key string
		var p95 float64
		var samples uint64
		var counts []uint64
		if err := rows.Scan(&key, &p95, &samples, &counts); err != nil {
			return nil, err
		}
		series := make([]int, buckets)
		for i, n := range counts {
			if i >= buckets {
				i = buckets - 1
			}
			series[i] += int(n)
		}
		read[key] = SeriesStat{Series: series, P95Ms: safeFloat(p95), Samples: samples}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for _, sl := range todo {
		st, ok := read[sl.Key]
		if !ok {
			st = SeriesStat{Series: make([]int, buckets)}
		}
		s.series.store(keyOf(sl), st, now)
		out[sl.Key] = st
	}
	return out, nil
}
