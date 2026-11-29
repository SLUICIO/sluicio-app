// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//
// The first-seen register (telemetry_first_seen): how old each piece of
// telemetry is, remembered past the telemetry tables' retention.
//
// The quarantine needs to know whether something existed before the
// observation window began. The supply queries cannot answer that: they
// read the window, so the earliest timestamp they see is never before its
// start, and with the default retention no older row exists to look for.
// Without this register every finding was quarantined, on every cell.
//
// Each evaluation records what it saw, and the register keeps the
// earliest. The first time a signal has nothing on record for an org
// (the first evaluation after an upgrade), it is filled from everything
// the telemetry tables still hold, so a cell whose retention is longer
// than the window is judged at once rather than a window later.
package advisor

import (
	"context"
	"fmt"
	"strconv"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
	"github.com/google/uuid"
)

// The register's namespaces. A metric's ServiceName is empty: the
// evaluators judge a metric by name across services.
const (
	seenMetric    = "metric"
	seenLog       = "log"
	seenAttribute = "attribute"
	seenSpan      = "span"
)

type seenKey struct{ signal, service, key string }

// FirstSeenSet is one org's register, as loaded for an evaluation.
type FirstSeenSet struct {
	at      map[seenKey]time.Time
	signals map[string]bool
}

// earliest is the older of what the register remembers and what this
// evaluation's supply saw. A supply time of zero (nothing seen) stays
// zero only when the register has nothing either.
func (s *FirstSeenSet) earliest(signal, service, key string, seen time.Time) time.Time {
	if s == nil {
		return seen
	}
	if t, ok := s.at[seenKey{signal, service, key}]; ok && (seen.IsZero() || t.Before(seen)) {
		return t
	}
	return seen
}

// LoadFirstSeen reads an org's register.
func LoadFirstSeen(ctx context.Context, conn driver.Conn, orgID uuid.UUID) (*FirstSeenSet, error) {
	rows, err := conn.Query(ctx, `
		SELECT Signal, ServiceName, Key, min(FirstSeen)
		FROM telemetry_first_seen
		WHERE OrganizationId = ?
		GROUP BY Signal, ServiceName, Key`, orgID.String())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	set := &FirstSeenSet{at: map[seenKey]time.Time{}, signals: map[string]bool{}}
	for rows.Next() {
		var k seenKey
		var t time.Time
		if err := rows.Scan(&k.signal, &k.service, &k.key, &t); err != nil {
			return nil, err
		}
		set.at[k] = t
		set.signals[k.signal] = true
	}
	return set, rows.Err()
}

// backfillFirstSeen fills a signal the register has nothing on from every
// row the telemetry tables still hold before `to`. Server side, so the
// rows never cross the wire. The attribute fill reads only the map's keys.
var backfillFirstSeen = map[string]string{
	seenMetric: `
		INSERT INTO telemetry_first_seen
		SELECT ?, 'metric', '', MetricName, min(Timestamp), now64(9)
		FROM metrics
		WHERE OrganizationId = ? AND Timestamp < ?
		GROUP BY MetricName`,
	seenLog: `
		INSERT INTO telemetry_first_seen
		SELECT ?, 'log', ServiceName,
		       toString(if(SeverityNumber = 0, 0, intDiv(SeverityNumber - 1, 4) * 4 + 1)) AS band,
		       min(Timestamp), now64(9)
		FROM logs
		WHERE OrganizationId = ? AND Timestamp < ?
		GROUP BY ServiceName, band`,
	seenAttribute: `
		INSERT INTO telemetry_first_seen
		SELECT ?, 'attribute', ServiceName, attrKey, min(Timestamp), now64(9)
		FROM traces
		ARRAY JOIN mapKeys(SpanAttributes) AS attrKey
		WHERE OrganizationId = ? AND Timestamp < ?
		GROUP BY ServiceName, attrKey`,
	// Span names can carry IDs or file names, so only names with enough
	// spans to ever clear T7's floor are filled (see droppable). One left
	// out counts as new until an evaluation records it.
	seenSpan: `
		INSERT INTO telemetry_first_seen
		SELECT ?, 'span', ServiceName, SpanName, min(Timestamp), now64(9)
		FROM traces
		WHERE OrganizationId = ? AND Timestamp < ? AND SpanKind = 'Internal'
		GROUP BY ServiceName, SpanName
		HAVING count() >= 100`,
}

// loadFirstSeenFilled loads the register, first filling any signal it has
// nothing on for the org.
func loadFirstSeenFilled(ctx context.Context, conn driver.Conn, orgID uuid.UUID, to time.Time) (*FirstSeenSet, error) {
	set, err := LoadFirstSeen(ctx, conn, orgID)
	if err != nil {
		return nil, err
	}
	filled := false
	for _, signal := range []string{seenMetric, seenLog, seenAttribute, seenSpan} {
		if set.signals[signal] {
			continue
		}
		if err := conn.Exec(ctx, backfillFirstSeen[signal], orgID.String(), orgID.String(), to); err != nil {
			return nil, fmt.Errorf("fill %s: %w", signal, err)
		}
		filled = true
	}
	if !filled {
		return set, nil
	}
	return LoadFirstSeen(ctx, conn, orgID)
}

// seenRow is one observation for the register.
type seenRow struct {
	key seenKey
	at  time.Time
}

// recordFirstSeen appends what an evaluation saw. The register keeps the
// minimum on merge, so recording a later time than it holds is harmless.
func recordFirstSeen(ctx context.Context, conn driver.Conn, orgID uuid.UUID, rows []seenRow, now time.Time) error {
	if len(rows) == 0 {
		return nil
	}
	batch, err := conn.PrepareBatch(ctx, `INSERT INTO telemetry_first_seen
		(OrganizationId, Signal, ServiceName, Key, FirstSeen, LastRecorded)`)
	if err != nil {
		return err
	}
	for _, r := range rows {
		if r.at.IsZero() {
			continue
		}
		if err := batch.Append(orgID.String(), r.key.signal, r.key.service, r.key.key, r.at, now); err != nil {
			return err
		}
	}
	return batch.Send()
}

// applyFirstSeen moves each supply row's first-seen time back to what the
// register remembers, and returns the rows to record. It is the one place
// the four supply shapes meet the register, so the evaluators keep
// reading FirstSeen as before.
func applyFirstSeen(set *FirstSeenSet, metrics []MetricSupply, streams []LogStreamSupply, attrs []SpanAttrSupply, names []SpanNameSupply) []seenRow {
	var rows []seenRow
	note := func(signal, service, key string, seen time.Time) time.Time {
		rows = append(rows, seenRow{seenKey{signal, service, key}, seen})
		return set.earliest(signal, service, key, seen)
	}
	for i := range metrics {
		m := &metrics[i]
		m.FirstSeen = note(seenMetric, "", m.Name, m.FirstSeen)
	}
	for i := range streams {
		s := &streams[i]
		s.FirstSeen = note(seenLog, s.Service, strconv.Itoa(int(s.SeverityNumber)), s.FirstSeen)
	}
	for i := range attrs {
		a := &attrs[i]
		a.FirstSeen = note(seenAttribute, a.Service, a.Key, a.FirstSeen)
	}
	for i := range names {
		n := &names[i]
		if !n.droppable() {
			// Never judged, so never recorded: see droppable.
			n.FirstSeen = set.earliest(seenSpan, n.Service, n.Name, n.FirstSeen)
			continue
		}
		n.FirstSeen = note(seenSpan, n.Service, n.Name, n.FirstSeen)
	}
	return rows
}
