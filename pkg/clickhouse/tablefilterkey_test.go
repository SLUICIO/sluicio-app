// SPDX-License-Identifier: FSL-1.1-Apache-2.0

package clickhouse

import (
	"context"
	"testing"
)

// The key follows the filter a read carries, so a cache keyed by it
// never hands one organization's or environment's answer to another.
func TestTableFilterKey(t *testing.T) {
	bg := context.Background()
	if k := TableFilterKey(bg); k != "" {
		t.Fatalf("no filter: key %q, want empty", k)
	}
	if k := TableFilterKey(WithTableFilter(bg, "", "")); k != "" {
		t.Fatalf("empty filter: key %q, want empty", k)
	}
	a := TableFilterKey(WithOrgFilter(bg, "org-a"))
	b := TableFilterKey(WithOrgFilter(bg, "org-b"))
	prod := TableFilterKey(WithTableFilter(bg, "org-a", "Environment = 'production'"))
	if a == "" || a == b || a == prod {
		t.Fatalf("keys not distinct: a=%q b=%q prod=%q", a, b, prod)
	}
	// A narrower filter set later replaces the earlier one, as the
	// ClickHouse setting does.
	if k := TableFilterKey(WithTableFilter(WithOrgFilter(bg, "org-a"), "org-a", "Environment = 'production'")); k != prod {
		t.Fatalf("later filter: key %q, want %q", k, prod)
	}
}
