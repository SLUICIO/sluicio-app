// SPDX-License-Identifier: FSL-1.1-Apache-2.0

package store

import (
	"fmt"
	"time"
)

// recentWindowEnd is how long ago a window may end and still be "the last
// hour", or whatever its length: a request's own now is at most its queueing
// time old.
const recentWindowEnd = time.Minute

// sharedWindowKey names a window in the keys of the shared reads
// (sharedReadTTL). A window ending now is named by its length alone, so
// every reader of "the last 24 hours" shares an answer although each asks
// for a slightly later one. One that ended earlier is a chosen period and
// is named by where it lies too: keyed by length alone, a day chosen in the
// past and the last 24 hours answered for each other, and whichever was
// read first showed as both, for every viewer, until it expired.
func sharedWindowKey(from, to, now time.Time) string {
	length := to.Sub(from).Round(time.Second)
	if now.Sub(to) <= recentWindowEnd {
		return length.String()
	}
	return fmt.Sprintf("%s@%d", length, to.Unix())
}
