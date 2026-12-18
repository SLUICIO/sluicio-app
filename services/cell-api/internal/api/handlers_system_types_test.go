// SPDX-License-Identifier: FSL-1.1-Apache-2.0

package api

import (
	"slices"
	"testing"
)

// The list reads alphabetically by name, with lower-case names among the
// others and a type the org made itself in its place.
func TestSystemTypesAreListedByName(t *testing.T) {
	var types []effectiveType
	for _, label := range []string{"RabbitMQ", "cert-manager", "PostgreSQL", "Apache Kafka", "Renovate", "Cassandra", "kgateway", "Debezium", "Our own broker"} {
		types = append(types, effectiveType{Template: monitoringTemplate{Kind: label, Label: label}})
	}
	sortTypesByLabel(types)
	var got []string
	for _, e := range types {
		got = append(got, e.Template.Label)
	}
	want := []string{"Apache Kafka", "Cassandra", "cert-manager", "Debezium", "kgateway", "Our own broker", "PostgreSQL", "RabbitMQ", "Renovate"}
	if !slices.Equal(got, want) {
		t.Errorf("order = %v, want %v", got, want)
	}
}
