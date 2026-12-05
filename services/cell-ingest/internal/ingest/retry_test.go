// SPDX-License-Identifier: FSL-1.1-Apache-2.0

package ingest

import (
	"context"
	"errors"
	"fmt"
	"net"
	"testing"
)

func TestRetryStale(t *testing.T) {
	stale := fmt.Errorf("send batch: write tcp 10.0.0.1:1->10.0.0.2:9000: %w", net.ErrClosed)

	calls := 0
	err := retryStale(context.Background(), func() error {
		calls++
		if calls == 1 {
			return stale
		}
		return nil
	})
	if err != nil || calls != 2 {
		t.Fatalf("a stale connection: err %v after %d calls, want one retry that succeeds", err, calls)
	}

	calls = 0
	other := errors.New("code: 252, too many parts")
	if err := retryStale(context.Background(), func() error { calls++; return other }); !errors.Is(err, other) || calls != 1 {
		t.Fatalf("another error: %v after %d calls, want it returned without a retry", err, calls)
	}

	calls = 0
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := retryStale(ctx, func() error { calls++; return stale }); calls != 1 || err == nil {
		t.Fatalf("an ended request: %v after %d calls, want no retry", err, calls)
	}

	calls = 0
	if err := retryStale(context.Background(), func() error { calls++; return stale }); calls != 2 || !errors.Is(err, net.ErrClosed) {
		t.Fatalf("stale twice: %v after %d calls, want one retry then the error", err, calls)
	}

	if !staleConnection(errors.New("read: use of closed network connection")) || staleConnection(errors.New("syntax error")) {
		t.Fatal("text-only classification is wrong")
	}
}
