// SPDX-License-Identifier: FSL-1.1-Apache-2.0

package catalog

import (
	"testing"
	"time"

	"github.com/sluicio/sluicio-app/services/cell-api/internal/store"
)

// Discovery reads one row per service and environment; the catalog still
// gets each service once, over its whole life.
func TestSplitDiscoveries(t *testing.T) {
	at := func(h int) time.Time { return time.Date(2026, 12, 18, h, 0, 0, 0, time.UTC) }
	services, envs := splitDiscoveries([]store.ServiceDiscovery{
		{ServiceName: "orders", Environment: "test", FirstSeen: at(3), LastSeen: at(9)},
		{ServiceName: "orders", Environment: "prod", ServiceNamespace: "shop", FirstSeen: at(1), LastSeen: at(5)},
		{ServiceName: "billing", FirstSeen: at(2), LastSeen: at(2)},
	})
	if len(services) != 2 || services[0] != (Discovery{ServiceName: "orders", ServiceNamespace: "shop", FirstSeen: at(1), LastSeen: at(9)}) {
		t.Errorf("services: %+v", services)
	}
	if len(envs) != 3 || envs[0].Environment != "test" || envs[2].Environment != "" {
		t.Errorf("environments: %+v", envs)
	}
}
