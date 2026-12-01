// SPDX-License-Identifier: FSL-1.1-Apache-2.0

package store

import (
	"reflect"
	"strings"
	"testing"
	"time"
)

// Picking warn and fatal keeps both ranges and skips error between them,
// which a severity floor cannot express.
func TestLogLevelsSkipALevel(t *testing.T) {
	clause, args := logLevelClause([]string{"fatal", "warn"})
	if clause != "(SeverityNumber BETWEEN ? AND ? OR SeverityNumber BETWEEN ? AND ?)" {
		t.Fatalf("clause = %s", clause)
	}
	if want := []any{int32(13), int32(16), int32(21), int32(24)}; !reflect.DeepEqual(args, want) {
		t.Fatalf("args = %v, want %v", args, want)
	}
}

func TestLogLevelsCoverEverySeverity(t *testing.T) {
	next := int32(1)
	for _, l := range LogLevels {
		if l.From != next {
			t.Fatalf("%s starts at %d, want %d", l.Name, l.From, next)
		}
		next = l.To + 1
	}
	if next != 25 {
		t.Fatalf("levels end at %d, want 24", next-1)
	}
}

func TestNoLevelsNoClause(t *testing.T) {
	if clause, _ := logLevelClause(nil); clause != "" {
		t.Fatalf("clause = %q", clause)
	}
	where, _ := logPredicates(LogQueryParams{From: time.Unix(0, 0), To: time.Unix(1, 0), Levels: []string{"error"}})
	if !strings.Contains(strings.Join(where, " AND "), "SeverityNumber BETWEEN") {
		t.Fatalf("levels missing from the shared predicates: %v", where)
	}
}
