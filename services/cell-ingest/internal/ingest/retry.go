// SPDX-License-Identifier: FSL-1.1-Apache-2.0

package ingest

import (
	"context"
	"errors"
	"io"
	"net"
	"strings"
	"syscall"
)

// staleConnection reports whether err came from a ClickHouse connection
// that was already closed when the insert took it from the pool, rather
// than from the insert itself. A load test saw about one metrics insert in
// every 45 minutes fail this way ("use of closed network connection"),
// after an earlier request was cancelled mid-insert.
func staleConnection(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, net.ErrClosed) || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) ||
		errors.Is(err, syscall.EPIPE) || errors.Is(err, syscall.ECONNRESET) {
		return true
	}
	// Some driver paths flatten the error into text.
	msg := err.Error()
	return strings.Contains(msg, "use of closed network connection") || strings.Contains(msg, "broken pipe") ||
		strings.Contains(msg, "connection reset by peer")
}

// retryStale runs insert, and once more if it failed on a stale
// connection: the second attempt takes another connection from the pool.
// Any other failure, or a request that has ended, is returned as it is,
// so a batch is never written twice for a reason other than a dead
// connection that wrote nothing.
func retryStale(ctx context.Context, insert func() error) error {
	err := insert()
	if !staleConnection(err) || ctx.Err() != nil {
		return err
	}
	return insert()
}
