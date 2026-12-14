// SPDX-License-Identifier: FSL-1.1-Apache-2.0

package store

import (
	"testing"
	"time"
)

// An answer is shared until its TTL, and as a copy: neither the reader nor
// the writer can change what the next reader gets.
func TestSharedCache(t *testing.T) {
	var c sharedCache[map[string][]EnvironmentVolume]
	now := time.Date(2026, 12, 14, 9, 0, 0, 0, time.UTC)
	written := map[string][]EnvironmentVolume{"loader": {{Environment: "production", Messages: 6}}}
	c.store("k", written, time.Minute, now, cloneEnvVolumes)
	written["loader"][0].Messages = 99

	got, ok := c.lookup("k", now.Add(59*time.Second), cloneEnvVolumes)
	if !ok || got["loader"][0].Messages != 6 {
		t.Fatalf("within the TTL: %+v, %v", got, ok)
	}
	got["loader"][0].Messages = 42
	got["archiver"] = nil
	if again, _ := c.lookup("k", now, cloneEnvVolumes); again["loader"][0].Messages != 6 || len(again) != 1 {
		t.Errorf("a reader's copy changed the shared answer: %+v", again)
	}
	if _, ok := c.lookup("k", now.Add(time.Minute), cloneEnvVolumes); ok {
		t.Error("answered after the TTL")
	}
	if _, ok := c.lookup("other", now, cloneEnvVolumes); ok {
		t.Error("answered another key")
	}
}
