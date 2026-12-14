// SPDX-License-Identifier: FSL-1.1-Apache-2.0

package store

import (
	"errors"
	"fmt"
	"testing"

	"github.com/ClickHouse/clickhouse-go/v2/lib/proto"
)

// A roll refused for the per-query memory ceiling is told apart from any
// other failure, also when wrapped, so only that one is retried by hour.
func TestIsMemoryLimit(t *testing.T) {
	limit := &proto.Exception{Code: 241, Name: "DB::Exception", Message: "Memory limit (for query) exceeded"}
	if !isMemoryLimit(limit) || !isMemoryLimit(fmt.Errorf("roll up x (Hour): %w", limit)) {
		t.Error("a memory limit refusal was not recognised")
	}
	for _, err := range []error{nil, errors.New("Memory limit (for query) exceeded"), &proto.Exception{Code: 159, Message: "timeout"}} {
		if isMemoryLimit(err) {
			t.Errorf("%v taken for a memory limit refusal", err)
		}
	}
}
