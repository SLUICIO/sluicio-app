// SPDX-License-Identifier: FSL-1.1-Apache-2.0

package api

import (
	"context"
	"fmt"
	"time"

	"github.com/sluicio/sluicio-app/services/cell-api/internal/store"
)

// metricNoDataLookback is how far back a preview that reads nothing looks
// for its metric before saying why. Longer than any check window, so a
// metric that is merely quiet right now is not reported as missing.
const metricNoDataLookback = 7 * 24 * time.Hour

// noMembersYet is why a check on an integration without members reads
// nothing: membership reconciles after the integration is saved.
const noMembersYet = "This integration has no member services yet, so the check has nothing to read."

// integrationMetricNoData explains why a metric check bound to an
// integration reads nothing over [from, to], or returns "" when the
// metric is in the integration's slice and was only quiet. serviceIn and
// groups are the slice the check reads (members plus metric sources).
//
// A check whose scope never holds its metric looks armed and is not, so
// the builder, the check's drawer and a dry run say which of the two
// mistakes it is: the services never report the metric, or they do and
// the integration's conditions exclude every point.
func (h *Handlers) integrationMetricNoData(ctx context.Context, metric string, serviceIn []string, groups [][]store.LogAttrFilter, from, to time.Time) string {
	if len(serviceIn) == 0 {
		return ""
	}
	inSlice, onServices, err := h.Store.MetricPresence(ctx, metric, serviceIn, groups, from, to)
	if err != nil {
		h.Logger.Warn("metric no-data reason failed", "err", err, "metric", metric)
		return ""
	}
	return metricNoDataReason(metric, inSlice, onServices, to.Sub(from))
}

// metricNoDataReason is the sentence for what MetricPresence found.
func metricNoDataReason(metric string, inSlice, onServices uint64, span time.Duration) string {
	period := periodText(span)
	switch {
	case onServices == 0:
		return fmt.Sprintf("No member or metric source of this integration reported %s in the %s. To read a metric of a service that is not a member, add that service as a metric source.", metric, period)
	case inSlice == 0:
		return fmt.Sprintf("This integration's services reported %s in the %s, but none of its points match the integration's conditions: a condition on an attribute the points carry, with another value, leaves them out.", metric, period)
	}
	return ""
}

// periodText names a look-back period in whole days or hours.
func periodText(d time.Duration) string {
	if days := int(d.Round(time.Hour).Hours()) / 24; days >= 1 && d >= 24*time.Hour {
		if days == 1 {
			return "last day"
		}
		return fmt.Sprintf("last %d days", days)
	}
	hours := int(d.Round(time.Hour).Hours())
	if hours <= 1 {
		return "last hour"
	}
	return fmt.Sprintf("last %d hours", hours)
}
