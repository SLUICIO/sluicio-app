// SPDX-License-Identifier: FSL-1.1-Apache-2.0

package api

import (
	"strings"
	"testing"
	"time"
)

func TestMetricNoDataReason(t *testing.T) {
	week := 7 * 24 * time.Hour
	if got := metricNoDataReason("app.queue.depth", 3, 3, week); got != "" {
		t.Errorf("in the slice, only quiet now: want no reason, got %q", got)
	}
	notReported := metricNoDataReason("app.queue.depth", 0, 0, week)
	if !strings.Contains(notReported, "No member or metric source") || !strings.Contains(notReported, "last 7 days") || !strings.Contains(notReported, "metric source") {
		t.Errorf("not reported: %q", notReported)
	}
	excluded := metricNoDataReason("app.queue.depth", 0, 12, week)
	if !strings.Contains(excluded, "none of its points match the integration's conditions") {
		t.Errorf("excluded by the conditions: %q", excluded)
	}
	if strings.Contains(notReported+excluded, "—") {
		t.Error("no em dashes in UI text")
	}
}

func TestPeriodText(t *testing.T) {
	for d, want := range map[time.Duration]string{
		7 * 24 * time.Hour:  "last 7 days",
		24 * time.Hour:      "last day",
		30 * 24 * time.Hour: "last 30 days",
		6 * time.Hour:       "last 6 hours",
		10 * time.Minute:    "last hour",
	} {
		if got := periodText(d); got != want {
			t.Errorf("%v: got %q, want %q", d, got, want)
		}
	}
}
