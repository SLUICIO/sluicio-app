// SPDX-License-Identifier: FSL-1.1-Apache-2.0

package store

import (
	"testing"
	"time"
)

// A recount renews the answers of the services it was about, and no more
// often than recountShare; one that comes sooner is shown after that.
func TestRecountsRenewSharedAnswers(t *testing.T) {
	var r recounts
	now := time.Date(2026, 12, 20, 15, 0, 0, 0, time.UTC)
	if r.of([]string{"orders"}, now) != 0 || r.any() != 0 {
		t.Fatal("a recount before any was made")
	}
	r.note([]string{"orders", "billing"}, now)
	first := r.of([]string{"orders", "shop"}, now)
	if first == 0 || r.of([]string{"shop"}, now) != 0 {
		t.Fatalf("orders %d, shop %d", first, r.of([]string{"shop"}, now))
	}
	r.note([]string{"orders"}, now.Add(20*time.Second))
	if got := r.of([]string{"orders"}, now.Add(21*time.Second)); got != first {
		t.Errorf("renewed again after 21 s")
	}
	if got := r.of([]string{"orders"}, now.Add(recountShare)); got <= first {
		t.Errorf("the second recount was never shown")
	}
	if r.any() < r.of([]string{"orders"}, now.Add(recountShare)) {
		t.Error("the read of all integrations may be older than what is asked for")
	}
}
