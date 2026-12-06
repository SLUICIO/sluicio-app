// SPDX-License-Identifier: FSL-1.1-Apache-2.0

package store

import (
	"context"
	"fmt"
	"sync/atomic"
)

// The configured environment key, materialized on every telemetry table
// (migration 0014, #47): its value on the resource and on the record.
const (
	keyResourceEnvColumn = "KeyResourceEnvironment"
	keyRecordEnvColumn   = "KeyRecordEnvironment"
)

// envColumnsKey is the configured key every stored part of every telemetry
// table holds in the columns above, nil while that is not known. Reads use
// the columns only when it equals the current setting, so a key that has
// just changed, a recompute still running, or a cell whose user may not
// alter tables all read the maps, which is slower and always right.
var envColumnsKey atomic.Pointer[string]

func envColumnsReadyFor(key string) bool {
	k := envColumnsKey.Load()
	return key != "" && k != nil && *k == key
}

// envColumnTables are the telemetry tables and their record-level maps.
var envColumnTables = []struct{ table, primary string }{
	{"traces", SpansPrimaryMap},
	{"logs", LogsPrimaryMap},
	{"metrics", MetricsPrimaryMap},
}

// SyncEnvironmentColumns brings the configured-key columns in line with
// the environment setting, and reports whether reads may use them.
//
// When a table's columns hold another key (their comment names the key
// they were computed for), their expression is changed and the stored data
// recomputed as a background mutation, which is what makes a key change
// apply to data already stored. Reads switch to the columns once no table
// has such a mutation left. Run at start and then periodically: it is a
// few reads of system tables when nothing has changed.
func (s *Store) SyncEnvironmentColumns(ctx context.Context) (bool, error) {
	key := CurrentEnvironmentConfig().Key
	if key == "" {
		envColumnsKey.Store(nil)
		return false, nil
	}
	if envColumnsReadyFor(key) {
		return true, nil
	}
	ready := true
	for _, t := range envColumnTables {
		comments := map[string]string{}
		rows, err := s.conn.Query(ctx, `
			SELECT name, comment FROM system.columns
			WHERE database = currentDatabase() AND table = ? AND name IN (?, ?)`,
			t.table, keyResourceEnvColumn, keyRecordEnvColumn)
		if err != nil {
			return false, fmt.Errorf("environment columns of %s: %w", t.table, err)
		}
		for rows.Next() {
			var name, comment string
			if err := rows.Scan(&name, &comment); err != nil {
				rows.Close()
				return false, err
			}
			comments[name] = comment
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return false, err
		}
		res, okRes := comments[keyResourceEnvColumn]
		rec, okRec := comments[keyRecordEnvColumn]
		if !okRes || !okRec {
			// Migration 0014 has not run yet; cell-ingest applies it.
			return false, nil
		}
		if res != key || rec != key {
			ready = false
			// The comment is written last: a pass that fails between the
			// steps leaves it naming another key, and the next pass starts
			// over rather than trusting data that was never recomputed.
			lit := sqlString(key)
			steps := []string{
				fmt.Sprintf(`ALTER TABLE %s
					MODIFY COLUMN %s LowCardinality(String) MATERIALIZED ResourceAttributes[%s] COMMENT '' CODEC(ZSTD(1)),
					MODIFY COLUMN %s LowCardinality(String) MATERIALIZED %s[%s] COMMENT '' CODEC(ZSTD(1))`,
					t.table, keyResourceEnvColumn, lit, keyRecordEnvColumn, t.primary, lit),
				fmt.Sprintf(`ALTER TABLE %s MATERIALIZE COLUMN %s`, t.table, keyResourceEnvColumn),
				fmt.Sprintf(`ALTER TABLE %s MATERIALIZE COLUMN %s`, t.table, keyRecordEnvColumn),
				fmt.Sprintf(`ALTER TABLE %s COMMENT COLUMN %s %s, COMMENT COLUMN %s %s`,
					t.table, keyResourceEnvColumn, lit, keyRecordEnvColumn, lit),
			}
			for _, q := range steps {
				if err := s.conn.Exec(ctx, q); err != nil {
					return false, fmt.Errorf("recompute the environment columns of %s: %w", t.table, err)
				}
			}
			continue
		}
		var pending uint64
		if err := s.conn.QueryRow(ctx, `
			SELECT count() FROM system.mutations
			WHERE database = currentDatabase() AND table = ? AND NOT is_done
			  AND (position(command, ?) > 0 OR position(command, ?) > 0)`,
			t.table, keyResourceEnvColumn, keyRecordEnvColumn).Scan(&pending); err != nil {
			return false, fmt.Errorf("environment column mutations of %s: %w", t.table, err)
		}
		if pending > 0 {
			ready = false
		}
	}
	if !ready {
		return false, nil
	}
	// The setting may have changed while the tables were read; the next
	// pass picks the new key up.
	if CurrentEnvironmentConfig().Key == key {
		envColumnsKey.Store(&key)
	}
	return envColumnsReadyFor(key), nil
}
