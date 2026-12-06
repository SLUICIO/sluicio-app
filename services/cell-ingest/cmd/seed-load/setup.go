// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//
// The configuration a cell needs to read the load estate the way a
// customer's does: a configuration-transfer bundle with the integrations,
// their completion and error rules and a dashboard of all of them, plus
// the environment setting (key and aliases), which is a cell setting with
// an endpoint of its own because changing it recomputes stored columns.
//
// The shapes mirror services/cell-api/internal/configtransfer, which this
// command cannot import; the import endpoint validates them.

package main

import "fmt"

type setupDoc struct {
	// Bundle goes to POST /api/v1/settings/config-import.
	Bundle bundle `json:"bundle"`
	// TelemetryEnvironment goes to PUT /api/v1/cell-settings/telemetry-environment.
	TelemetryEnvironment telemetryEnvironment `json:"telemetry_environment"`
	// Retention goes to PATCH /api/v1/cell-settings/retention: as many
	// days as the history. Past 14 days that needs a licence; the nightly
	// gate's week does not, and its rollups have only the week to rebuild.
	Retention map[string]int `json:"retention"`
}

type telemetryEnvironment struct {
	Key     string            `json:"key,omitempty"`
	Aliases map[string]string `json:"aliases,omitempty"`
	Roles   map[string]string `json:"roles,omitempty"`
	OpenOn  string            `json:"open_on,omitempty"`
}

type bundle struct {
	FormatVersion int            `json:"format_version"`
	AppVersion    string         `json:"app_version"`
	ExportedAt    string         `json:"exported_at"`
	Source        map[string]any `json:"source"`
	Sections      sections       `json:"sections"`
}

type sections struct {
	Integrations []bIntegration `json:"integrations"`
	AlertRules   []bAlertRule   `json:"alert_rules"`
	Dashboards   []bDashboard   `json:"dashboards"`
}

type bIntegration struct {
	Slug        string     `json:"slug"`
	Name        string     `json:"name"`
	Description string     `json:"description,omitempty"`
	BadgePublic bool       `json:"badge_public"`
	RuleMatch   string     `json:"rule_match"`
	Matchers    []bMatcher `json:"matchers"`
}

type bMatcher struct {
	Attribute          string `json:"attribute"`
	Operator           string `json:"operator"`
	Value              string `json:"value"`
	MatchGroup         int    `json:"match_group"`
	IncludeDescendants bool   `json:"include_descendants,omitempty"`
}

type bAlertRule struct {
	Name               string         `json:"name"`
	Signal             string         `json:"signal"`
	RuleSpec           map[string]any `json:"rule_spec"`
	Severity           string         `json:"severity"`
	EvaluationInterval string         `json:"evaluation_interval"`
	Enabled            bool           `json:"enabled"`
	Integration        string         `json:"integration"`
	Source             string         `json:"source"`
	DisplayOnService   bool           `json:"display_on_service"`
	// ResolveMode is required by the import: trace rules resolve by hand
	// (migration 0038).
	ResolveMode string `json:"resolve_mode"`
}

type bDashboard struct {
	Name              string           `json:"name"`
	IsDefault         bool             `json:"is_default"`
	AutoIncludeAll    bool             `json:"auto_include_all"`
	DefaultWidgetType string           `json:"default_widget_type"`
	Position          int              `json:"position"`
	Items             []bDashboardItem `json:"items"`
}

type bDashboardItem struct {
	WidgetType  string `json:"widget_type"`
	Position    int    `json:"position"`
	EntityKind  string `json:"entity_kind"`
	Integration string `json:"integration"`
}

// widgets cycle over the dashboard so every stats shape is read: the
// sparkline series, the error count and the p95.
var widgets = []string{"traffic_sparkline", "traffic_sparkline", "error_count", "latency_p95"}

// envSetup is the environment configuration for a key: OpenTelemetry's
// own key needs nothing configured, a custom key needs the key and the
// aliases that turn its short values into names.
func envSetup(envKey string) ([]envChoice, telemetryEnvironment) {
	if envKey == "deployment.environment.name" || envKey == "deployment.environment" {
		return []envChoice{{"production", 0.85}, {"acceptance", 0.10}, {"test", 0.05}},
			telemetryEnvironment{Roles: map[string]string{"production": "production"}, OpenOn: "production"}
	}
	return []envChoice{{"prd", 0.85}, {"acc", 0.10}, {"test", 0.05}},
		telemetryEnvironment{
			Key:     envKey,
			Aliases: map[string]string{"prd": "production", "acc": "acceptance"},
			Roles:   map[string]string{"production": "production"},
			OpenOn:  "production",
		}
}

// matchers are how a flow's members select its telemetry.
func matchers(f flow) []bMatcher {
	svc := func(name string, group int) bMatcher {
		return bMatcher{Attribute: "service.name", Operator: "equals", Value: name, MatchGroup: group}
	}
	var ms []bMatcher
	switch f.Kind {
	case kindShared:
		for g, h := range f.Hops {
			ms = append(ms, svc(h.Service, g))
			if h.Service == esbGateway || h.Service == esbRouter {
				ms = append(ms, bMatcher{Attribute: "integration.flow", Operator: "equals", Value: f.FlowKey, MatchGroup: g})
			}
		}
	case kindDescendants:
		ms = append(ms,
			svc(b2bHub, 0),
			bMatcher{Attribute: "http.route", Operator: "equals", Value: f.FlowKey, MatchGroup: 0, IncludeDescendants: true},
			svc(f.Hops[len(f.Hops)-1].Service, 1),
		)
	case kindPrefix:
		ms = append(ms, bMatcher{Attribute: "service.name", Operator: "prefix", Value: f.Hops[0].Service[:len(f.Hops[0].Service)-len("extract")], MatchGroup: 0})
	default:
		for g, h := range f.Hops {
			ms = append(ms, svc(h.Service, g))
		}
	}
	return ms
}

// hasCompletionRule: the first chain flows of every ten carry a
// completion rule, so the alert engine evaluates a dozen of them, as on
// a cell that uses them.
func hasCompletionRule(f flow) bool { return f.Kind == kindChain && f.Index%10 < 2 && len(f.Hops) > 1 }

// hasErrorRule: every third integration alerts on errors.
func hasErrorRule(f flow) bool { return f.Index%3 == 0 }

func buildSetup(est estate, envKey string, days int) setupDoc {
	_, te := envSetup(envKey)
	b := bundle{
		FormatVersion: 1, AppVersion: "0.0.0-load", ExportedAt: "2026-12-04T00:00:00Z",
		Source: map[string]any{"org_slug": "load-estate", "org_name": "Load estate"},
	}
	dash := bDashboard{Name: "All integrations", IsDefault: true, DefaultWidgetType: "traffic_sparkline"}
	for i, f := range est.integrations() {
		mode := "any"
		if f.RuleMatchAll {
			mode = "all"
		}
		b.Sections.Integrations = append(b.Sections.Integrations, bIntegration{
			Slug: f.Slug, Name: f.Name, RuleMatch: mode, Matchers: matchers(f),
			Description: fmt.Sprintf("Load estate: a %s flow over %d services.", f.Kind, len(f.Hops)),
		})
		if hasCompletionRule(f) {
			first, last := f.Hops[0], f.Hops[len(f.Hops)-1]
			b.Sections.AlertRules = append(b.Sections.AlertRules, bAlertRule{
				Name: f.Name + " completes", Signal: "trace", Severity: "warning",
				EvaluationInterval: "00:01:00", Enabled: true, Integration: f.Slug, Source: "telemetry", ResolveMode: "manual",
				RuleSpec: map[string]any{
					"kind":                    "trace_completion",
					"start_span_name":         first.EntryName,
					"default_timeout_seconds": 600,
					"stages": []map[string]any{{
						"spans":           []map[string]any{{"service": last.Service, "span_name": last.EntryName}},
						"span_names":      []string{last.EntryName},
						"timeout_seconds": 600,
					}},
				},
			})
		}
		if hasErrorRule(f) {
			b.Sections.AlertRules = append(b.Sections.AlertRules, bAlertRule{
				Name: f.Name + " errors", Signal: "trace", Severity: "warning",
				EvaluationInterval: "00:01:00", Enabled: true, Integration: f.Slug, Source: "telemetry", ResolveMode: "manual",
				RuleSpec: map[string]any{"kind": "trace_error", "threshold": 20, "window_seconds": 300},
			})
		}
		dash.Items = append(dash.Items, bDashboardItem{
			WidgetType: widgets[i%len(widgets)], Position: i, EntityKind: "integration", Integration: f.Slug,
		})
	}
	b.Sections.Dashboards = []bDashboard{dash}
	return setupDoc{Bundle: b, TelemetryEnvironment: te, Retention: map[string]int{"traces_days": days, "logs_days": days, "metrics_days": days}}
}
