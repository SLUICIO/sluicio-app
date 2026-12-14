// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//
// The two Pulsar types against what a Pulsar 5.0.1 broker actually sent
// (testdata/pulsar-5.0.1.txt), scraped and over OTLP. A check naming a
// metric or a label the broker does not produce is armed and can never
// fire, and nothing else would notice.
package api

import (
	"testing"
)

var pulsarKinds = map[string]string{"pulsar": "prometheus", "pulsar-otel": "otlp"}

// Each check reads a metric its own export scheme carries, and splits and
// filters on labels that metric has.
func TestPulsarChecksReadWhatTheBrokerEmits(t *testing.T) {
	c := loadCapture(t, "testdata/pulsar-5.0.1.txt")
	for kind, proc := range pulsarKinds {
		tm := builtInTemplate(t, kind)
		if len(tm.Checks) == 0 {
			t.Fatalf("%s has no checks", kind)
		}
		for _, chk := range tm.Checks {
			labels, ok := c.metrics[proc][chk.Metric]
			if !ok {
				t.Errorf("%s / %q: the broker's %s export has no %s", kind, chk.Name, proc, chk.Metric)
				continue
			}
			if chk.SplitBy != "" && !labels[chk.SplitBy] {
				t.Errorf("%s / %q: %s has no label %q to split by", kind, chk.Name, chk.Metric, chk.SplitBy)
			}
			for _, a := range chk.Attrs {
				if !labels[a.Key] {
					t.Errorf("%s / %q: %s has no label %q to filter on", kind, chk.Name, chk.Metric, a.Key)
				}
			}
		}
	}
}

// A broker is recognised as the type of the scheme it exports, and as no
// other type: a check on the other scheme would never see data.
func TestPulsarDetection(t *testing.T) {
	c := loadCapture(t, "testdata/pulsar-5.0.1.txt")
	for kind, proc := range pulsarKinds {
		names := make([]string, 0, len(c.metrics[proc]))
		for n := range c.metrics[proc] {
			names = append(names, n)
		}
		for _, tm := range monitoringTemplates {
			got := metricsMatchPrefixes(names, tm.DetectPrefixes)
			if want := tm.Kind == kind; got != want {
				t.Errorf("the %s export detects %q = %v, want %v", proc, tm.Kind, got, want)
			}
		}
	}
	// A Pulsar client's own metrics are not a broker.
	client := []string{"pulsar.client.producer.message.send.duration", "pulsar_client_consumer_message_received_count"}
	for kind := range pulsarKinds {
		if metricsMatchPrefixes(client, builtInTemplate(t, kind).DetectPrefixes) {
			t.Errorf("client metrics detect %q", kind)
		}
	}
}

// The two types watch the same failures, so a broker gets the same checks
// whichever way it exports.
func TestPulsarTypesWatchTheSameFailures(t *testing.T) {
	names := func(kind string) map[string]bool {
		out := map[string]bool{}
		for _, chk := range builtInTemplate(t, kind).Checks {
			out[chk.Name] = true
		}
		return out
	}
	prom, otel := names("pulsar"), names("pulsar-otel")
	if len(prom) != len(otel) {
		t.Fatalf("pulsar has %d checks, pulsar-otel %d", len(prom), len(otel))
	}
	for n := range prom {
		if !otel[n] {
			t.Errorf("pulsar-otel has no %q", n)
		}
	}
}

func TestPulsarTypesExportCleanly(t *testing.T) {
	for kind := range pulsarKinds {
		tm := builtInTemplate(t, kind)
		doc := systemTypeDoc{Format: SystemTypeDocFormat, Key: tm.Kind, Label: tm.Label, IsSystem: tm.System, DetectPrefixes: tm.DetectPrefixes}
		for _, chk := range tm.Checks {
			doc.Checks = append(doc.Checks, checkToDoc(systemCheckToCustom(chk)))
		}
		if err := validateSystemTypeDoc(&doc); err != nil {
			t.Errorf("%s: %v", kind, err)
		}
	}
}
