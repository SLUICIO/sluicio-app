// SPDX-License-Identifier: FSL-1.1-Apache-2.0

package collectors

import (
	"strings"
	"testing"
)

const trimBase = `processors:
  batch: {}
exporters:
  otlp_http/sluicio:
    endpoint: https://ingest.example.test
  otlp/other:
    endpoint: other.example.test:4317
service:
  pipelines:
    metrics:
      receivers: [otlp]
      processors: [batch]
      exporters: [otlp_http/sluicio]
    logs:
      receivers: [otlp]
      exporters: [otlp_http/sluicio]
    traces:
      receivers: [otlp]
      exporters: [otlp_http/sluicio, otlp/other]
`

func cond(context, c string) FilterCondition {
	s, ok := FilterSignalFor(context)
	if !ok {
		panic(context)
	}
	return FilterCondition{Signal: s, Condition: c}
}

func TestAddFiltersAcrossSignals(t *testing.T) {
	conds := []FilterCondition{
		cond("metric", `IsMatch(name, "^rabbitmq\\.")`),
		cond("datapoint", `metric.name == "http.server.duration" and attributes["http.route"] == "/health"`),
		cond("log_record", `resource.attributes["service.name"] == "orders" and severity_number < SEVERITY_NUMBER_WARN`),
		cond("span", `resource.attributes["service.name"] == "noisy"`),
	}
	got, err := AddFilters(trimBase, "filter", TrimProcessorName, conds, SluicioExporter{})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(got.Changed, ",") != "metrics,logs" {
		t.Fatalf("changed = %v", got.Changed)
	}
	// The traces pipeline also feeds another backend, which would lose the
	// spans too: left alone, and said so.
	if len(got.Skipped) != 1 || got.Skipped[0].Pipeline != "traces" {
		t.Fatalf("skipped = %v", got.Skipped)
	}
	for _, want := range []string{
		"filter/sluicio-trim:",
		"error_mode: ignore",
		"metric:",
		"datapoint:",
		"log_record:",
		`- 'IsMatch(name, "^rabbitmq\\.")'`,
		"processors: [filter/sluicio-trim, batch]",
	} {
		if !strings.Contains(got.Config, want) {
			t.Errorf("config lacks %q:\n%s", want, got.Config)
		}
	}
	if strings.Contains(got.Config, "span:") {
		t.Errorf("a span condition was written with no pipeline to use it:\n%s", got.Config)
	}

	// The same trim again changes nothing.
	again, err := AddFilters(got.Config, "filter", TrimProcessorName, conds, SluicioExporter{})
	if err != nil {
		t.Fatal(err)
	}
	if !again.AlreadyDropped || again.Config != "" {
		t.Fatalf("second trim: already=%v config=%q", again.AlreadyDropped, again.Config)
	}
}

func TestAddFiltersNowhereToPutIt(t *testing.T) {
	got, err := AddFilters(trimBase, "filter", TrimProcessorName,
		[]FilterCondition{cond("span", `resource.attributes["service.name"] == "noisy"`)}, SluicioExporter{})
	if err != nil {
		t.Fatal(err)
	}
	if got.AlreadyDropped || got.Config != "" || len(got.Changed) != 0 {
		t.Fatalf("got %+v", got)
	}
}

func TestAddFiltersRefusesWhatIsNotOneCondition(t *testing.T) {
	for _, c := range [][]FilterCondition{
		nil,
		{cond("span", "")},
		{cond("span", "a == 1\nprocessors: {}")},
	} {
		if _, err := AddFilters(trimBase, "filter", TrimProcessorName, c, SluicioExporter{}); err == nil {
			t.Errorf("accepted %v", c)
		}
	}
	if _, ok := FilterSignalFor("resource"); ok {
		t.Error("an unknown context was given a signal")
	}
}
