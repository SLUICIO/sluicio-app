// SPDX-License-Identifier: FSL-1.1-Apache-2.0

package store

import (
	"context"
	"fmt"
	"strings"
	"time"

	imclickhouse "github.com/sluicio/sluicio-app/pkg/clickhouse"
)

// IntegrationTraffic is one integration's messages per bucket over a
// window, and how many of them failed, on TrafficGrid(from, to): what the
// integration's message count says in one number, spread over time.
//
// startSpans is the start-span gate of its trace-completion rules, as for
// MessageCounts. A message counts in every bucket it has spans of the slice
// in, as the sparkline does, so one that runs across a boundary is in both,
// and a failure is in the bucket it happened in. With a gate only the
// messages with a start span near them count (startGate).
//
// The answer is shared like the sparkline's, for sharedReadTTL of the
// window, and comes from the rollups where they cover it.
func (s *Store) IntegrationTraffic(ctx context.Context, sl IntegrationSlice, startSpans []string, from, to time.Time) (SeriesStat, error) {
	grid := TrafficGrid(from, to)
	if len(sl.Services) == 0 {
		return grid.Zero(), nil
	}
	now := time.Now()
	window := to.Sub(from).Round(time.Second)
	key := fmt.Sprintf("traffic|%d|%s|%s|%d|%d|%s|%q|%q|%s", lateRecounts.of(sl.Services, now), imclickhouse.TableFilterKey(ctx), sharedWindowKey(from, to, now), grid.Start.Unix(), grid.N,
		sl.Key, strings.Join(sl.Services, "\x00"), strings.Join(startSpans, "\x00"), groupsKey(sl.Groups))
	if st, ok := s.series.lookup(key, now); ok {
		return st, nil
	}
	st, err := s.integrationTraffic(ctx, sl, startSpans, from, to, grid)
	if err != nil {
		return SeriesStat{}, err
	}
	s.series.store(key, st, sharedReadTTL(window), now)
	return st, nil
}

func (s *Store) integrationTraffic(ctx context.Context, sl IntegrationSlice, startSpans []string, from, to time.Time, grid SeriesGrid) (SeriesStat, error) {
	if len(startSpans) == 0 {
		rolled, _, err := s.readRollups(ctx, []IntegrationSlice{sl}, from, to, grid)
		if err != nil {
			return SeriesStat{}, err
		}
		if st, ok := rolled[sl.Key]; ok {
			return st.SeriesStat, nil
		}
	} else if g, ok := grainFor(to.Sub(from)); ok {
		if inner, args, ok := messageParts(g, sl, startSpans, from, to); ok {
			read, err := s.mergeRollupRows(ctx, g, inner, args, grid)
			if err != nil {
				return SeriesStat{}, err
			}
			if st, ok := read[sl.Key]; ok {
				return st.SeriesStat, nil
			}
			return grid.Zero(), nil
		}
	}
	sliceSQL, sliceArgs := checkSliceClause(sl.Groups, from, to)
	args := append([]any{from, to}, anyStrings(sl.Services)...)
	args = append(args, sliceArgs...)
	if len(startSpans) > 0 {
		gate, gateArgs := startGate(sl.Services, startSpans, from, to)
		sliceSQL += " AND " + gate
		args = append(args, gateArgs...)
	}
	return s.readTraffic(ctx, grid, `
		SELECT `+trafficBucket(grid, "Timestamp")+` AS b,
		       toUInt64(uniqExact(TraceId)) AS messages,
		       toUInt64(uniqExactIf(TraceId, StatusCode = 'Error')) AS failed
		FROM traces
		WHERE Timestamp >= ? AND Timestamp <= ? AND ServiceName IN (`+marks(len(sl.Services))+`)`+sliceSQL+`
		GROUP BY b`, args)
}

// trafficBucket is the position of a time column's bucket on grid.
func trafficBucket(grid SeriesGrid, column string) string {
	return fmt.Sprintf("toInt64(intDiv(toUnixTimestamp(%s) - %d, %d))", column, grid.Start.Unix(), int64(grid.Step/time.Second))
}

func (s *Store) readTraffic(ctx context.Context, grid SeriesGrid, q string, args []any) (SeriesStat, error) {
	rows, err := s.conn.Query(ctx, q, args...)
	if err != nil {
		return SeriesStat{}, fmt.Errorf("integration traffic: %w", err)
	}
	defer rows.Close()
	st := grid.Zero()
	for rows.Next() {
		var b int64
		var messages, failed uint64
		if err := rows.Scan(&b, &messages, &failed); err != nil {
			return SeriesStat{}, err
		}
		i := min(max(int(b), 0), grid.N-1)
		st.Series[i] += int(messages)
		st.Failed[i] += int(failed)
	}
	return st, rows.Err()
}

func marks(n int) string { return strings.TrimSuffix(strings.Repeat("?,", n), ",") }
