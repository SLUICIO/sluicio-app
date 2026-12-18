// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//
// The platform types (Argo CD, Harbor, cert-manager, Kargo, Grafana
// Alloy, kube-state-metrics, Renovate) and the databases (PostgreSQL,
// MySQL, Cassandra) against what each of them actually sent while the
// failures the checks describe were provoked. A check naming a metric, a
// label or a state the system does not produce is armed and can never
// fire, and nothing else would notice.
package api

import (
	"regexp"
	"testing"
)

// platformTypes maps each metric-based type to its capture and to the
// processes in it that the type describes.
var platformTypes = map[string]struct {
	file  string
	procs []string
}{
	"argocd":             {"testdata/argocd-3.6.7.txt", []string{"controller"}},
	"harbor":             {"testdata/harbor-2.16.0.txt", []string{"exporter"}},
	"harbor-jobservice":  {"testdata/harbor-2.16.0.txt", []string{"jobservice"}},
	"cert-manager":       {"testdata/cert-manager-1.21.3.txt", []string{"controller"}},
	"kargo":              {"testdata/kargo-1.12.7.txt", []string{"controller"}},
	"alloy":              {"testdata/alloy-1.11.3.txt", []string{"services", "k8s-monitoring"}},
	"kube-state-metrics": {"testdata/k8s-monitoring-4.6.3.txt", []string{"kube-state-metrics"}},
	"postgresql":         {"testdata/postgresql-18.txt", []string{"server"}},
	"mysql":              {"testdata/mysql-8.4.txt", []string{"server"}},
	"cassandra":          {"testdata/cassandra-5.0.txt", []string{"scraper", "agent"}},
}

// notProvoked lists the checks whose state the capture could not bring
// about. The reasons are taken from Kargo's source
// (pkg/controller/stages/regular_stages.go and api/v1alpha1/stage_types.go).
var notProvoked = map[string]bool{
	"Kargo verification failed": true,
	"Kargo stage unhealthy":     true,
}

func TestPlatformChecksReadWhatTheSystemEmits(t *testing.T) {
	for kind, pt := range platformTypes {
		c := loadCapture(t, pt.file)
		proc := pt.procs[0]
		tm := builtInTemplate(t, kind)
		if len(tm.Checks) == 0 {
			t.Fatalf("%s has no checks", kind)
		}
		for _, chk := range tm.Checks {
			labels, ok := c.metrics[proc][chk.Metric]
			if !ok {
				t.Errorf("%s / %q: %s does not emit %s", kind, chk.Name, proc, chk.Metric)
				continue
			}
			if chk.SplitBy != "" && !labels[chk.SplitBy] {
				t.Errorf("%s / %q: %s has no label %q to split by", kind, chk.Name, chk.Metric, chk.SplitBy)
			}
			for _, a := range chk.Attrs {
				if !labels[a.Key] {
					t.Errorf("%s / %q: %s has no label %q to filter on", kind, chk.Name, chk.Metric, a.Key)
					continue
				}
				if notProvoked[chk.Name] {
					continue
				}
				seen := false
				for _, v := range c.values[proc][chk.Metric+" "+a.Key] {
					if a.Op == "matches" {
						seen = seen || regexp.MustCompile(a.Value).MatchString(v)
					} else {
						seen = seen || v == a.Value
					}
				}
				if !seen {
					t.Errorf("%s / %q: %s never had %s %s %q", kind, chk.Name, chk.Metric, a.Key, a.Op, a.Value)
				}
			}
		}
	}
}

// Each captured process is recognised as its own type and as no other,
// and a process no type describes (Argo CD's API server, the kubelet,
// cert-manager's webhook) is recognised as nothing.
func TestPlatformDetection(t *testing.T) {
	owner := map[string]map[string]string{}
	for kind, pt := range platformTypes {
		if owner[pt.file] == nil {
			owner[pt.file] = map[string]string{}
		}
		for _, p := range pt.procs {
			owner[pt.file][p] = kind
		}
	}
	for file, procs := range owner {
		c := loadCapture(t, file)
		for proc := range c.metrics {
			for _, tm := range monitoringTemplates {
				got := metricsMatchPrefixes(c.names(proc), tm.DetectPrefixes)
				if want := tm.Kind == procs[proc]; got != want {
					t.Errorf("%s: %s detects %q = %v, want %v", file, proc, tm.Kind, got, want)
				}
			}
		}
	}
}

// The Collector is still recognised by its own telemetry, under the
// narrower prefix that keeps Alloy out.
func TestCollectorDetection(t *testing.T) {
	collector := []string{"otelcol_exporter_sent_spans", "otelcol_process_memory_rss", "otelcol_process_uptime", "otelcol_receiver_accepted_spans"}
	for _, tm := range monitoringTemplates {
		got := metricsMatchPrefixes(collector, tm.DetectPrefixes)
		if want := tm.Kind == "otel-collector"; got != want {
			t.Errorf("a Collector detects %q = %v, want %v", tm.Kind, got, want)
		}
	}
}

// Renovate is recognised by its span attributes, and its trace checks
// select spans that only a run with that fault has.
func TestRenovateChecksMatchTheSpans(t *testing.T) {
	c := loadCapture(t, "testdata/renovate-45.41.4.txt")
	for _, tm := range monitoringTemplates {
		got := metricsMatchPrefixes(c.spanAttrs, tm.DetectSpanAttrs)
		if want := tm.Kind == "renovate"; got != want {
			t.Errorf("renovate spans detect %q = %v, want %v", tm.Kind, got, want)
		}
	}
	attrs := map[string]bool{"span.name": true}
	for _, k := range c.spanAttrs {
		attrs[k] = true
	}
	has := func(name string, failed bool) bool {
		for _, s := range c.spans {
			if s.name == name && s.failed == failed {
				return true
			}
		}
		return false
	}
	for _, chk := range builtInTemplate(t, "renovate").Checks {
		if chk.Signal == "trace_error" && len(chk.Attrs) == 0 {
			t.Errorf("%q counts every failed span, and a good run has failed GET spans", chk.Name)
		}
		for _, a := range chk.Attrs {
			if !attrs[a.Key] {
				t.Errorf("%q: no span carries %q", chk.Name, a.Key)
			}
			if a.Key == "span.name" && !has(a.Value, chk.Signal == "trace_error") {
				t.Errorf("%q: no captured span %q with failed=%v", chk.Name, a.Value, chk.Signal == "trace_error")
			}
		}
	}
	// What the comments on the type rest on.
	if !has("GET", true) {
		t.Error("the capture has no failed GET span")
	}
	if has("run", true) {
		t.Error("the root span is marked failed after all: check it instead of config")
	}
}

func TestPlatformTypesExportCleanly(t *testing.T) {
	kinds := []string{"renovate", "otel-collector"}
	for kind := range platformTypes {
		kinds = append(kinds, kind)
	}
	for _, kind := range kinds {
		tm := builtInTemplate(t, kind)
		doc := systemTypeDoc{Format: SystemTypeDocFormat, Key: tm.Kind, Label: tm.Label, IsSystem: tm.System, DetectPrefixes: tm.DetectPrefixes, DetectSpanAttrs: tm.DetectSpanAttrs}
		for _, chk := range tm.Checks {
			doc.Checks = append(doc.Checks, checkToDoc(systemCheckToCustom(chk)))
		}
		if err := validateSystemTypeDoc(&doc); err != nil {
			t.Errorf("%s: %v", kind, err)
		}
	}
}
