// SPDX-License-Identifier: FSL-1.1-Apache-2.0

package api

import (
	"testing"

	"github.com/sluicio/sluicio-app/services/cell-api/internal/alerting"
)

// The dashboard showed "Airflow · GL posting to ERP" as needing attention
// with "0 unhealthy services": the scheduler was stopped, so it was both
// silent and firing its heartbeat check, and the count read only members
// that emitted. The count must say unhealthy wherever the status does.
func TestUnhealthyMembersAgreesWithTheStatus(t *testing.T) {
	members := []string{"airflow-scheduler", "airflow-triggerer", "airflow-apiserver"}
	scopes := map[string]alerting.ServiceFiring{
		"airflow-scheduler": {Any: true, Process: true},
		// A span-level check: one DAG failed. It speaks for a service-only
		// integration and not for a slice.
		"airflow-triggerer": {Any: true},
		// Firing, but not a member.
		"rabbitmq": {Any: true, Process: true},
	}
	for _, slice := range []bool{false, true} {
		got := unhealthyMembers(members, scopes, slice)
		want := 2
		if slice {
			want = 1
		}
		if got != want {
			t.Errorf("slice=%v: unhealthyMembers = %d, want %d", slice, got, want)
		}
		status := integrationRollupStatus(integrationHealth{Slice: slice, MemberFiring: memberFiring(members, scopes)})
		if (got > 0) != (status == "unhealthy") {
			t.Errorf("slice=%v: %d unhealthy members beside status %q", slice, got, status)
		}
	}
	if n := unhealthyMembers(members, map[string]alerting.ServiceFiring{}, false); n != 0 {
		t.Errorf("nothing firing: unhealthyMembers = %d, want 0", n)
	}
}
