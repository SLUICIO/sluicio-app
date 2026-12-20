// SPDX-License-Identifier: FSL-1.1-Apache-2.0

package store

import (
	"sync"
	"time"
)

// recountShare is the least time between two renewals of a service's
// shared answers after late telemetry was counted. A gated integration's
// count scans the window's spans, and telemetry that is always late would
// have it scan a week at every tick of the rollup job.
const recountShare = time.Minute

// recounts remembers when the rollup job last counted late telemetry, per
// service. The shared reads (sharedReadTTL) have it in their keys: an
// answer for a week is kept ten minutes, and until it expired the card went
// on showing fewer messages than the list, which reads the spans.
type recounts struct {
	mu       sync.Mutex
	latest   time.Time
	services map[string]recount
}

type recount struct {
	// at: the newest recount. shown: the one the keys name, which follows
	// at no more often than recountShare.
	at, shown, shownAt time.Time
}

var lateRecounts recounts

// NoteRecounted is called by the rollup job after it counted late
// telemetry for an integration with these services.
func NoteRecounted(services []string) { lateRecounts.note(services, time.Now()) }

func (r *recounts) note(services []string, now time.Time) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.services == nil {
		r.services = map[string]recount{}
	}
	for _, s := range services {
		e := r.services[s]
		e.at = now
		r.services[s] = e
	}
	r.latest = now
}

// of returns the part of a shared read's key that changes once late
// telemetry of one of the services was counted.
func (r *recounts) of(services []string, now time.Time) int64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	var newest int64
	for _, s := range services {
		e, ok := r.services[s]
		if !ok {
			continue
		}
		if e.at.After(e.shown) && now.Sub(e.shownAt) >= recountShare {
			e.shown, e.shownAt = e.at, now
			r.services[s] = e
		}
		if !e.shown.IsZero() {
			newest = max(newest, e.shown.UnixMilli())
		}
	}
	return newest
}

// any is the same for the read of every integration at once, which the
// others are answered from: it is never older than what they ask for.
func (r *recounts) any() int64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.latest.IsZero() {
		return 0
	}
	return r.latest.UnixMilli()
}

// keysOnce makes each slice's key once per read. Made again when the answer
// is stored, a recount during the read would file the answer from before it
// under the key of the one after.
func keysOnce(key func(IntegrationSlice) string) func(IntegrationSlice) string {
	keys := map[string]string{}
	return func(sl IntegrationSlice) string {
		k, ok := keys[sl.Key]
		if !ok {
			k = key(sl)
			keys[sl.Key] = k
		}
		return k
	}
}
