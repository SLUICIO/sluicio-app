// SPDX-License-Identifier: FSL-1.1-Apache-2.0

package main

import (
	"testing"
	"time"
)

// A new integration has no environments until its service is known. That
// answer must not outlive the tick it was read in, or the first alerts
// name no environment; a real one is kept for minutes.
func TestEmptyEnvironmentListingIsReadAgain(t *testing.T) {
	now := time.Now()
	for _, c := range []struct {
		name string
		envs []string
		age  time.Duration
		want bool
	}{
		{"none, same tick", nil, 5 * time.Second, true},
		{"none, next tick", nil, 30 * time.Second, false},
		{"known, next tick", []string{"production"}, 30 * time.Second, true},
		{"only without a name, next tick", []string{""}, 30 * time.Second, true},
		{"known, minutes later", []string{"production"}, 6 * time.Minute, false},
	} {
		if got := (environmentListing{envs: c.envs, at: now.Add(-c.age)}).fresh(now); got != c.want {
			t.Errorf("%s: fresh = %v, want %v", c.name, got, c.want)
		}
	}
}
