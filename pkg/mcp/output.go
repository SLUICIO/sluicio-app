// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//
// Output schemas (issue #8, WS1) — what each tool RETURNS, declared up
// front so a client knows the shape before it calls.
//
// Why bother, when the payload is already JSON? Because without a
// declared shape a model has to call a tool to find out what a tool
// gives back. It burns a turn discovering that services live under
// `services` and their health under `status`, and on a cold start it
// guesses — usually a plausible-but-wrong field name, then retries. The
// schema turns that discovery into something the client reads once,
// alongside the input schema, and plans against.
//
// Two rules keep these from becoming a liability.
//
// Every object is `additionalProperties: true`. A schema is a promise a
// client may VALIDATE against, so an exhaustive one turns "cell-api grew
// a field" into "the agent's call failed" — the schema would make the
// API less evolvable than it is. These describe what is worth keying
// off, not everything present.
//
// `required` names only the envelope key, never a field inside an item.
// The envelope is the contract (renaming `services` is a breaking API
// change either way); item fields are frequently conditional —
// `sample_trace_id` is absent when nothing errored, `slug` only on
// integrations — and marking them required would fail valid responses.
//
// The one runtime claim is that a tool's payload is a JSON OBJECT, since
// structuredContent must be one. That holds for every endpoint here;
// structuredResult enforces it rather than trusting it, and
// TestEveryToolDeclaresAnOutputSchema plus the e2e round-trip check
// catch a handler that changes shape.

package mcp

import (
	"encoding/json"
	"fmt"
)

// outSchema builds a result schema. Extra fields are always allowed —
// see the file comment.
func outSchema(props map[string]any, required ...string) map[string]any {
	out := map[string]any{
		"type":                 "object",
		"properties":           props,
		"additionalProperties": true,
	}
	if len(required) > 0 {
		out["required"] = required
	}
	return out
}

// arrOf describes a list of objects by the fields worth keying off. Nil
// props means "objects, shape not worth pinning" — a free-form block
// where naming a few keys would imply the rest don't exist.
func arrOf(desc string, itemProps map[string]any) map[string]any {
	return map[string]any{
		"type":        "array",
		"description": desc,
		"items":       objOf("", itemProps),
	}
}

func objOf(desc string, props map[string]any) map[string]any {
	out := map[string]any{"type": "object", "additionalProperties": true}
	if desc != "" {
		out["description"] = desc
	}
	// An empty `properties` is legal but reads as "this object has no
	// fields"; omitting it says "unconstrained", which is what we mean.
	if len(props) > 0 {
		out["properties"] = props
	}
	return out
}

func strOut(desc string) map[string]any { return map[string]any{"type": "string", "description": desc} }
func numOut(desc string) map[string]any { return map[string]any{"type": "number", "description": desc} }
func intOut(desc string) map[string]any {
	return map[string]any{"type": "integer", "description": desc}
}
func boolOut(desc string) map[string]any {
	return map[string]any{"type": "boolean", "description": desc}
}

func strArr(desc string) map[string]any {
	return map[string]any{"type": "array", "description": desc, "items": map[string]any{"type": "string"}}
}

// windowOut is the from/to echo most endpoints attach, so an agent can
// state the period it is reporting on instead of inferring it.
var windowOut = objOf("The period the numbers cover.", map[string]any{
	"from": strOut("Start of the window (RFC3339)."),
	"to":   strOut("End of the window (RFC3339)."),
})

// ── shared item shapes ─────────────────────────────────────────────────

// failingCheckItem is one firing alert instance as the health feeds
// report it. Same shape in /errors, /unhealthy and the cell brief.
var failingCheckItem = map[string]any{
	"rule_name":        strOut("The alert rule that is firing."),
	"severity":         strOut("info | warning | critical."),
	"summary":          strOut("Human-readable description of the firing condition."),
	"started_at":       strOut("When it started firing (RFC3339). Current state — not windowed."),
	"target_kind":      strOut("service | integration | global."),
	"service_name":     strOut("The service it fired on, when target_kind is service."),
	"integration_name": strOut("The integration it fired on, when target_kind is integration."),
	"environment":      strOut("The environment it fired in, for a check read per environment or a delayed trace. Absent when it is about every environment."),
	"trace_id":         strOut("The delayed trace a trace-completion check fired for: pass to sluicio_get_trace. Absent for other checks."),
}

var errorServiceItem = map[string]any{
	"service_name":    strOut("The erroring service."),
	"error_traces":    intOut("Number of error traces in the window."),
	"first_error_at":  strOut("First error in the window (RFC3339)."),
	"last_error_at":   strOut("Most recent error (RFC3339)."),
	"sample_trace_id": strOut("A trace id to pass to sluicio_get_trace. Absent if none was captured."),
}

// schemaUsageItem is one service's link to a schema.
var schemaUsageItem = map[string]any{
	"service_name":  strOut("The service."),
	"direction":     strOut("in (receives it), out (sends it) or handles (works with it; the span said neither)."),
	"manual":        boolOut("A person set the link."),
	"observed":      boolOut("The telemetry shows it."),
	"environments":  strArr("The environments it was seen in; an empty string is telemetry without one."),
	"first_seen_at": strOut("First seen (RFC3339)."),
	"last_seen_at":  strOut("Last seen (RFC3339)."),
}

var schemaDependencyItem = map[string]any{
	"schema_id":    strOut("The schema."),
	"source":       strOut("The service that sends it."),
	"target":       strOut("The service that receives it."),
	"state":        strOut("observed (a trace joins them) | assumed (no trace does) | confirmed (assumed, and a person agreed) | dismissed."),
	"joined":       intOut("Messages a trace followed across."),
	"sent":         intOut("Times the source sent it, for one no trace joins."),
	"received":     intOut("Times the target received it, for one no trace joins."),
	"environments": strArr("The environments it was seen in."),
	"evidence":     strArr("Beyond the same schema in the right order: same_destination, same_id, only_pair, volume."),
	"reason":       strOut("Why it is there, in a sentence to quote."),
	"last_seen_at": strOut("Last received (RFC3339)."),
	"decided_by":   strOut("Who confirmed or dismissed it."),
	"decided_at":   strOut("When (RFC3339)."),
}

var schemaItem = map[string]any{
	"id":          strOut("Schema id (uuid), pass to sluicio_get_schema."),
	"name":        strOut("The message type."),
	"version":     strOut("Version, when the catalogue keeps several."),
	"kind":        strOut("schema, example or other."),
	"description": strOut("What it is."),
	"format":      strOut("The body's syntax: json, xml, avro and so on. Empty when it has no body."),
	"content":     strOut("The body. Empty in a list, and for a discovered schema nobody has described yet."),
	"origin":      strOut("manual (a person made it), discovered (read from telemetry) or registry (kept by a schema registry, and changed there)."),
	"registry": objOf("Where a registry schema comes from.", map[string]any{
		"id":          strOut("The connection. Absent when it has been deleted."),
		"name":        strOut("The connection's name."),
		"group":       strOut("The schema group in the registry."),
		"schema":      strOut("The schema's id in the registry."),
		"format":      strOut("The registry's own format string, such as Avro/1.11."),
		"url":         strOut("Where this version is in the registry."),
		"default":     boolOut("The version the registry gives when none is named."),
		"modified_at": strOut("When the registry last changed it (RFC3339)."),
	}),
	"documentation_url": strOut("The registry's link to its documentation."),
	"labels":            map[string]any{"type": "object", "description": "The registry's labels, by name.", "additionalProperties": true},
	"removed_at":        strOut("When the registry no longer had it. It stays here while a service or a map points at it."),
	"source_attribute":  strOut("The span attribute a discovered one was read from."),
	"observed_name":     strOut("The name the telemetry uses, which stays when the schema is renamed."),
	"first_seen_at":     strOut("First seen in telemetry (RFC3339)."),
	"last_seen_at":      strOut("Last seen in telemetry (RFC3339)."),
	"usage_count":       intOut("Entries in usage."),
	"usage":             arrOf("The services that use it, of those the caller may see.", schemaUsageItem),
}

// serviceSummaryItem is the per-service rollup the services list
// returns. The errors feed reuses it verbatim, so it lives here rather
// than being described twice and drifting apart.
var serviceSummaryItem = map[string]any{
	"service_name":      strOut("The OTel service.name — the id used everywhere else."),
	"service_namespace": strOut("The OTel service.namespace, when set."),
	"status":            strOut("ok | errors | unhealthy | quiet. quiet means no traffic in the window — widen it before concluding a service is idle."),
	"trace_count":       intOut("Traces in the window."),
	"error_trace_count": intOut("Error traces in the window."),
	"first_seen":        strOut("First ever seen (RFC3339)."),
	"last_seen":         strOut("Most recent telemetry (RFC3339)."),
	"integrations": arrOf("Integrations this service belongs to.", map[string]any{
		"id": strOut("Integration id (uuid)."), "slug": strOut("Integration slug."), "name": strOut("Integration name."),
	}),
	"service_facets": arrOf("What the service does — the input/output kinds it handles (http, queue, database, …). A service may carry several.", map[string]any{
		"slug":   strOut("Facet key, e.g. http, queue, database."),
		"name":   strOut("Display label."),
		"source": strOut("auto when detected from telemetry, manual when an operator set it."),
	}),
	"is_system":        boolOut("True when the service is marked as a system (broker, database, …)."),
	"upstream_count":   intOut("Distinct callers in the dependency graph."),
	"downstream_count": intOut("Distinct callees."),
	"tags":             arrOf("Tags applied to the service.", map[string]any{"slug": strOut("Tag slug."), "name": strOut("Tag name.")}),
	"links":            arrOf("External links the team keeps for the service: runbook, console, repository. Absent when none.", linkItem),
}

// linkItem is one external link of an integration, service or system.
// Sluicio does not fetch what is behind it.
var linkItem = map[string]any{
	"label": strOut("What the link is, as the team named it. Empty means show the URL's host."),
	"url":   strOut("An http or https address."),
}

// unhealthyEntityItem is an integration or system grouped with the
// reasons it is unhealthy — the shape that makes sluicio_health worth
// calling over sluicio_errors.
var unhealthyEntityItem = map[string]any{
	"id":             strOut("Entity id (uuid)."),
	"name":           strOut("Entity name."),
	"slug":           strOut("Integration slug (integrations only)."),
	"type_key":       strOut("System type key (systems only)."),
	"status":         strOut("unhealthy | errors."),
	"failing_checks": arrOf("The firing health checks that explain the status.", failingCheckItem),
	"error_services": arrOf("Member services with errors in the window.", errorServiceItem),
}

// ── per-tool schemas ───────────────────────────────────────────────────

var (
	cellBriefOut = outSchema(map[string]any{
		"company":      strOut("Organisation name."),
		"environment":  strOut("Deployment environment label, e.g. production. Name it before acting."),
		"generated_at": strOut("When the brief was built (RFC3339)."),
		"window":       strOut("The period the counts cover, e.g. 24h."),
		"counts": objOf("Cell shape and health rollup.", map[string]any{
			"integrations":       intOut("Total integrations."),
			"systems":            intOut("Total systems."),
			"services":           intOut("Total discovered services."),
			"unhealthy_services": intOut("Services currently unhealthy."),
			"erroring_services":  intOut("Services with errors in the window."),
			"quiet_services":     intOut("Services with no traffic in the window."),
			"alert_rules":        intOut("Alert rules configured."),
		}),
		"incidents": arrOf("What is firing right now, worst severity first. Capped.", map[string]any{
			"rule_name": strOut("The rule that is firing."),
			"severity":  strOut("info | warning | critical."),
			"target":    strOut("The service or integration it fired on."),
			"since":     strOut("When it started firing (RFC3339)."),
			"summary":   strOut("Human-readable description."),
			"runbook":   strOut("The org's playbook for this rule. Follow it rather than inventing one."),
			"link":      strOut("Deep link into the UI, when available."),
		}),
		"unmonitored_services":  strArr("Services with traffic that no alert rule watches."),
		"unmonitored_truncated": boolOut("True when the unmonitored list was capped."),
		"pending_proposals":     intOut("Agent proposals awaiting human review."),
		"hint":                  strOut("Which tool to reach for next."),
	}, "counts", "incidents")

	listIntegrationsOut = outSchema(map[string]any{
		"integrations": arrOf("The org's integrations, visibility-filtered.", map[string]any{
			"id":                           strOut("Integration id (uuid) — pass to sluicio_get_integration."),
			"name":                         strOut("Display name."),
			"slug":                         strOut("Stable slug."),
			"description":                  strOut("Free-text description."),
			"status":                       strOut("ok | errors | unhealthy | quiet."),
			"trace_count":                  intOut("Traces in the window."),
			"error_trace_count":            intOut("Error traces in the window."),
			"delayed_trace_count":          intOut("Traces that breached a completion SLA."),
			"service_count":                intOut("Member services."),
			"services":                     strArr("Member service names."),
			"tags":                         arrOf("Tags applied to the integration.", map[string]any{"slug": strOut("Tag slug."), "name": strOut("Tag name.")}),
			"declared_environments":        strArr("Environments the integration is expected to run in. \"\" is (no environment)."),
			"notify_unacknowledged_errors": boolOut("Whether a notification goes out, through the integration's profile, when its services record errors nobody has acknowledged. Off by default."),
			"environments": arrOf("Status per environment, worst first: every environment its traffic came from in the window plus the declared ones.", map[string]any{
				"environment":       strOut("Environment name; \"\" is (no environment)."),
				"status":            strOut("ok | errors | unhealthy | quiet, in this environment alone."),
				"trace_count":       intOut("Traces in this environment."),
				"error_trace_count": intOut("Error traces in this environment."),
				"declared":          boolOut("The integration declares this environment; a declared one with no traffic reads quiet."),
			}),
		}),
		"metadata_fields": arrOf("Custom metadata fields defined for this org.", map[string]any{
			"key": strOut("Field key."), "label": strOut("Display label."), "type": strOut("Value type."),
		}),
		"window": windowOut,
	}, "integrations")

	listServicesOut = outSchema(map[string]any{
		"services": arrOf("Discovered services with traffic and health over the window.", serviceSummaryItem),
		"window":   windowOut,
	}, "services")

	listSystemsOut = outSchema(map[string]any{
		"systems": arrOf("Systems — entities spanning member services.", map[string]any{
			"id":           strOut("System id (uuid) — pass to sluicio_get_system."),
			"name":         strOut("Display name."),
			"type_key":     strOut("System type key, e.g. rabbitmq. Look it up in sluicio_system_types."),
			"description":  strOut("Free-text description."),
			"members":      strArr("Member service names."),
			"member_count": intOut("Number of members."),
			"status":       strOut("Rolled-up health across members."),
			"docs_url":     strOut("Documentation for this system type on docs.sluicio.com."),
		}),
	}, "systems")

	listSchemasOut = outSchema(map[string]any{
		"schemas": arrOf("The schema catalogue, by name.", schemaItem),
		"discovery": objOf("Whether schemas are read from telemetry.", map[string]any{
			"enabled":     boolOut("An attribute that names the message type is configured."),
			"last_run_at": strOut("When the telemetry was last read for it (RFC3339)."),
		}),
	}, "schemas")

	getSchemaOut = outSchema(map[string]any{
		"schema": objOf("The schema, with its body.", schemaItem),
		"usage":  arrOf("The services that use it.", schemaUsageItem),
	}, "schema")

	schemaTopologyOut = outSchema(map[string]any{
		"enabled": boolOut("Schemas are read from telemetry. When false, there is nothing to show until an administrator picks the attribute that names the message type."),
		"schemas": arrOf("The schemas seen, with the services on each.", map[string]any{
			"id": strOut("Schema id (uuid), pass to sluicio_get_schema."), "name": strOut("The message type."), "version": strOut("Version, when the catalogue keeps several."),
			"senders": strArr("Services that sent it."), "receivers": strArr("Services that received it."), "handlers": strArr("Services that worked with it; the span said neither."),
			"unresolved": boolOut("Several services send it and several receive it, and nothing tells which belong together."),
		}),
		"steps": arrOf("A service that sent one schema while handling another.", map[string]any{
			"from_schema_id": strOut("The schema it received."), "to_schema_id": strOut("The schema it sent."), "service": strOut("The service."),
			"count": intOut("Times in the window."), "last_seen_at": strOut("Last time (RFC3339)."),
		}),
		"dependencies": arrOf("A service that receives what another sends.", schemaDependencyItem),
		"dismissed":    arrOf("Assumed ones a person said are wrong. Do not suggest them again.", schemaDependencyItem),
		"environments": strArr("The environments it was seen in; an empty string is telemetry without one."),
	}, "enabled", "schemas", "steps", "dependencies")

	getSystemOut = outSchema(map[string]any{
		"system": objOf("The system entity.", map[string]any{
			"id": strOut("System id (uuid)."), "name": strOut("Display name."),
			"type_key": strOut("System type key."), "description": strOut("Free-text description."),
			"members": strArr("Member service names."), "member_count": intOut("Number of members."),
			"status": strOut("Rolled-up health."), "docs_url": strOut("Type documentation URL."),
		}),
		"members":    arrOf("Member services with their own health over the window.", serviceSummaryItem),
		"can_manage": boolOut("Whether the calling token could edit this system."),
		"links":      arrOf("The system's own external links, in their order: vendor console, support, runbook.", linkItem),
		"member_links": arrOf("External links of its member services, shown with the service they belong to.", map[string]any{
			"service": strOut("The member service the link belongs to."),
			"label":   strOut("What the link is. Empty means show the URL's host."),
			"url":     strOut("An http or https address."),
		}),
		"window": windowOut,
	}, "system")

	systemTypesOut = outSchema(map[string]any{
		"system_types": arrOf("The system-types catalog: built-in plus this org's custom types.", map[string]any{
			"key":             strOut("Type key, e.g. rabbitmq."),
			"label":           strOut("Display label."),
			"built_in":        boolOut("False for org-defined types."),
			"is_system":       boolOut("Whether services of this type are treated as systems."),
			"detect_prefixes": strArr("Attribute prefixes that identify this type in telemetry."),
			"checks": arrOf("Starter health checks shipped with the type — what a new instance gets when the template is applied.", map[string]any{
				"name":        strOut("Check name."),
				"description": strOut("What the check is for."),
				"metric":      strOut("The metric it watches."),
				"agg":         strOut("Aggregation: avg, max, sum, …"),
				"op":          strOut("Comparison: gt, lt, …"),
				"severity":    strOut("info | warning | critical."),
			}),
			"docs_url": strOut("This type's page on docs.sluicio.com."),
		}),
	}, "system_types")

	errorsOut = outSchema(map[string]any{
		"failing_checks": arrOf("Health checks firing right now. Current state — not windowed.", failingCheckItem),
		"open_errors":    arrOf("Services with unacknowledged errors in the window.", errorServiceItem),
		"services":       arrOf("The unhealthy and erroring services themselves, worst first — the same per-service summary sluicio_list_services returns, filtered to the ones in trouble.", serviceSummaryItem),
		"counts":         objOf("Totals per category.", nil),
		"window":         windowOut,
	}, "failing_checks", "open_errors")

	unhealthyOut = outSchema(map[string]any{
		"integrations": arrOf("Unhealthy or erroring integrations, each with the reasons.", unhealthyEntityItem),
		"systems":      arrOf("Unhealthy or erroring systems, each with the reasons.", unhealthyEntityItem),
		"other": objOf("Failures that belong to no integration or system.", map[string]any{
			"failing_checks": arrOf("Firing checks with no owning entity.", failingCheckItem),
			"error_services": arrOf("Erroring services with no owning entity.", errorServiceItem),
		}),
		"counts": objOf("Totals per category.", nil),
		"window": windowOut,
	}, "integrations", "systems")

	digestOut = outSchema(map[string]any{
		"new_services": arrOf("Services first seen since the last visit.", map[string]any{
			"service_name": strOut("Service name."), "namespace": strOut("OTel namespace, when set."),
			"first_seen_at": strOut("When it first appeared (RFC3339)."),
		}),
		"failures": arrOf("Checks that started failing since the last visit.", map[string]any{
			"rule_name": strOut("The rule."), "severity": strOut("info | warning | critical."),
			"state": strOut("firing | resolved."), "started_at": strOut("When it started (RFC3339)."),
			"environment": strOut("The environment it is about; \"\" is (no environment). Absent when it is about every environment."),
		}),
		"shared": arrOf("Newly shared resources.", nil),
		"counts": objOf("Totals per category. other_environments is what is new outside the environment asked for.", nil),
		"since":  strOut("The digest's starting point (RFC3339)."),
	}, "new_services", "failures")

	metricCatalogOut = outSchema(map[string]any{
		"metrics": arrOf("Metrics ingested in the window.", map[string]any{
			"name":         strOut("Metric name — pass to sluicio_metric_series."),
			"type":         strOut("OTLP instrument type (gauge, sum, histogram)."),
			"unit":         strOut("Unit, when declared."),
			"value":        numOut("Most recent value."),
			"aggregation":  strOut("How series are combined for display."),
			"series_count": intOut("Distinct series under this name."),
			"point_count":  intOut("Datapoints in the window."),
			"rule_count":   intOut("Alert rules watching this metric. 0 means nobody is alerting on it."),
			"last_seen":    strOut("Most recent datapoint (RFC3339)."),
		}),
		"total_series": intOut("Series across all matching metrics."),
		"step_seconds": intOut("Bucket width used for the sparklines."),
		"window":       windowOut,
	}, "metrics")

	metricSeriesOut = outSchema(map[string]any{
		"metric":      strOut("The metric name queried."),
		"type":        strOut("OTLP instrument type."),
		"aggregation": strOut("How datapoints were aggregated per bucket."),
		"series": arrOf("One entry per emitting service.", map[string]any{
			"service_name": strOut("The emitting service."),
			"points": arrOf("Time-ordered datapoints, one per bucket.", map[string]any{
				"bucket": strOut("Bucket start (RFC3339)."),
				"value":  numOut("Aggregated value in that bucket."),
			}),
		}),
		"step_seconds": intOut("Bucket width in seconds."),
		"window":       windowOut,
	}, "series")

	integrationTrafficOut = outSchema(map[string]any{
		"messages":     intOut("Messages in the whole window, the integration's message count."),
		"failed":       intOut("How many of them failed."),
		"step_seconds": intOut("Bucket width in seconds."),
		"buckets": arrOf("Time-ordered, every bucket of the window, zero where nothing went through. The first and the last hold only their part of the window.", map[string]any{
			"start":    strOut("Bucket start (RFC3339)."),
			"messages": intOut("Messages with activity in the bucket. One that runs across a boundary is in both buckets, so the sum can exceed the total, unless a trace-completion rule names a start span: then each is counted once, where it started."),
			"failed":   intOut("Failed messages in the bucket."),
		}),
		"window": windowOut,
	}, "messages", "failed", "buckets")

	searchTracesOut = outSchema(map[string]any{
		"message_columns": arrOf("The columns the results were read with, in order: an integration's own, or the defaults.", messageColumnItem),
		"start_spans":     strArr("With an integration whose trace-completion rules name a start span: the span names one of which a trace needs to count as its message. Only such traces are returned, as in the integration's message count, unless all_traces is set."),
		"resolved_attributes": arrOf("Attribute keys given as a column label, and the key each was searched as.", map[string]any{
			"given": strOut("What the call named the attribute, e.g. Invoice Id."),
			"key":   strOut("The attribute key searched, e.g. iId."),
		}),
		"spans_included": intOut("How many results carry their spans, with include_spans."),
		"results": arrOf("Matching traces. Drill in with sluicio_get_trace.", map[string]any{
			"columns":       objOf("The message's column values under the column labels, e.g. Invoice Id: 123, as the Messages view shows them.", nil),
			"promoted":      objOf("The same values keyed by attribute key.", nil),
			"spans":         arrOf("With include_spans, every span of the trace (the integration's slice of it when one was given).", spanItem),
			"payload_links": objOf("Links to the message's payload, keyed by the configured link attribute (e.g. io.payload.url). Each holds links: the distinct addresses, earliest first (for a flow, where the message entered), each with the spans that carried it; and more: how many distinct links were left out beyond 20. A link without url is a value that is not an address. Sluicio does not fetch the payload: hand the url to the person asking, whose own access opens it. Absent when the message carries none.", nil),
			"schemas": objOf("The types of message in the trace, read from the telemetry. Absent when it names none.", map[string]any{
				"schemas": arrOf("The schemas, the earliest first.", map[string]any{
					"id":   strOut("The schema in the catalogue, for sluicio_get_schema. Absent for a type that is not in it."),
					"name": strOut("Its name. Which version was sent is not known."),
					"services": arrOf("What each service did with it.", map[string]any{
						"service":   strOut("Service name."),
						"direction": strOut("in (received), out (sent) or handles."),
					}),
				}),
				"more": intOut("How many more the message carried."),
			}),
			"completion": arrOf("With an integration: where the message stands against each of its enabled trace-completion rules. complete means every stage was reached; waiting and delayed name the stage it has not reached yet, inside or past that stage's timeout.", map[string]any{
				"rule_id":    strOut("The trace-completion rule."),
				"rule_name":  strOut("Its name, e.g. Send step must complete."),
				"state":      strOut("complete | waiting | delayed | not_started. not_started: the rule does not follow the trace, which never emitted its start span or ran in an environment the rule does not cover."),
				"stage":      intOut("The 1-based stage it is waiting or delayed at; absent when complete or not started."),
				"stage_name": strOut("That stage's span(s), e.g. create iqpl-sftp."),
				"stages":     intOut("How many stages the rule has."),
				"reached":    intOut("How many stages the trace has passed, in order."),
			}),
			"trace_id":          strOut("Trace id (hex) — pass to sluicio_get_trace."),
			"trace_start":       strOut("When the trace started (RFC3339)."),
			"duration_ms":       numOut("End-to-end duration in milliseconds."),
			"has_error":         boolOut("Whether any span failed."),
			"matched_service":   strOut("The service whose span matched the filters."),
			"matched_span_name": strOut("The matching span's name."),
			"service_count":     intOut("Distinct services in the trace."),
			"total_spans":       intOut("Spans in the trace."),
			"exception_type":    strOut("What failed: the type of the first exception a failing span recorded, e.g. System.InvalidOperationException. Absent when none did."),
			"exception_message": strOut("That exception's message."),
		}),
		"total":       intOut("Matches returned. With a non-null next_cursor this is a lower bound, not the true total."),
		"next_cursor": objOf("Pass back to page further. Null when the result set is complete.", nil),
		"window":      windowOut,
	}, "results")

	getIntegrationOut = outSchema(map[string]any{
		"integration": objOf("The integration itself.", map[string]any{
			"id": strOut("Integration id (uuid)."), "name": strOut("Display name."),
			"slug": strOut("Stable slug."), "description": strOut("Free-text description."),
			"message_columns": arrOf("The columns of its Messages view: which attributes it shows and what it calls them. A label can be used as an attribute key in sluicio_search_traces. Empty means the default columns.", messageColumnItem),
		}),
		"services": arrOf("Member services with per-service stats over the window.", serviceSummaryItem),
		"matchers": arrOf("The rules that attach services to this integration.", map[string]any{
			"attribute": strOut("The telemetry attribute matched, e.g. service.name."),
			"operator":  strOut("How it is compared: equals, prefix, …"),
			"value":     strOut("The value matched against."),
		}),
		"sources": arrOf("Metric and log sources: telemetry from services that are NOT members (a broker's queue, say) that is evidence about this integration. Never in the flow or the message counts; read by its Metrics and Logs and its metric and log checks.", map[string]any{
			"signal":          strOut("metrics or logs."),
			"origin_kind":     strOut("service or system."),
			"origin_name":     strOut("The service, or the system's name."),
			"origin_services": strArr("The services the origin is now."),
			"conditions": arrOf("Conditions on the rows' attributes, AND-ed.", map[string]any{
				"attribute": strOut("Attribute key."), "operator": strOut("equals, prefix, regex, …"), "value": strOut("Value."),
			}),
			"metric_names": strArr("Metric sources: which metrics, as globs. Empty is all."),
		}),
		"status":                strOut("Rolled-up status across members."),
		"tags":                  arrOf("Tags applied.", map[string]any{"slug": strOut("Tag slug."), "name": strOut("Tag name.")}),
		"links":                 arrOf("External links the team keeps for the integration, in their order: runbook, vendor console, repository, ticket queue. Point a person at these rather than guessing where to go.", linkItem),
		"message_count":         intOut("Messages (traces) in the window."),
		"error_message_count":   intOut("Failed messages in the window."),
		"delayed_message_count": intOut("Messages that breached a completion SLA."),
		"open_error_count":      intOut("Unacknowledged errors."),
		"failing_check_count":   intOut("Health checks firing now."),
		"health_checks": objOf("The integration's health checks and where each stands, as sluicio_list_alert_rules returns them.", map[string]any{
			"rules":  arrOf("Checks bound to this integration.", ruleItem),
			"states": objOf("Rule id → its state now.", nil),
		}),
		"completion_rules": objOf("Its trace-completion rules, as sluicio_list_completion_rules returns them.", map[string]any{
			"rules": arrOf("The rules.", nil),
		}),
		"service_schemas": map[string]any{
			"type":                 "object",
			"description":          "Member service → the schemas it receives and sends: a list of {schema_id, name, version, format, direction (in, out or handles), manual (a person set it), observed (the telemetry shows it), registry (the schema registry that keeps it), removed (that registry no longer has it)}. Pass schema_id to sluicio_get_schema for the body.",
			"additionalProperties": true,
		},
		"window": windowOut,
	}, "integration")

	searchLogsOut = outSchema(map[string]any{
		"logs": arrOf("Matching log records, newest first.", map[string]any{
			"timestamp":           strOut("Event time (RFC3339)."),
			"severity_number":     intOut("OTLP SeverityNumber: 9 info, 13 warn, 17 error, 21 fatal."),
			"severity_text":       strOut("The emitter's own severity label."),
			"body":                strOut("The log message."),
			"service_name":        strOut("Emitting service."),
			"trace_id":            strOut("Correlated trace id, when the record carries one — pass to sluicio_get_trace."),
			"span_id":             strOut("Correlated span id, when present."),
			"scope_name":          strOut("Instrumentation scope."),
			"log_attributes":      objOf("Record-level attributes.", nil),
			"resource_attributes": objOf("Resource-level attributes.", nil),
		}),
		"next_cursor": objOf("Pass back to page further. Null when the result set is complete.", nil),
		"window":      windowOut,
	}, "logs")

	alertInstancesOut = outSchema(map[string]any{
		"instances": arrOf("Rule firings, newest first — history, not the open-error feed.", map[string]any{
			"id":            strOut("Instance id (uuid)."),
			"alert_rule_id": strOut("The rule's id (uuid) — pass to sluicio_propose_check_tuning."),
			"rule_name":     strOut("Rule name."),
			"severity":      strOut("info | warning | critical."),
			"state":         strOut("firing | resolved."),
			"summary":       strOut("Human-readable description of the firing condition."),
			"started_at":    strOut("When it began firing (RFC3339)."),
			"ended_at":      strOut("When it resolved (RFC3339). Absent while still firing."),
			"environment":   strOut("The environment it is about. Absent when it is about every environment."),
			"trace_id":      strOut("The delayed trace a trace-completion alert waits on: pass to sluicio_get_trace."),
		}),
	}, "instances")

	// usageSignalOut is the per-signal block; identical for metrics, logs
	// and traces except that only logs and traces break down by service.
	usageSignalOut = func(withServices bool) map[string]any {
		props := map[string]any{
			"total":             intOut("Rows ingested in the window."),
			"unused":            intOut("How many of them no alert rule watches."),
			"unused_rows":       intOut("Row count behind the unused figure."),
			"est_bytes_per_day": numOut("Estimated compressed bytes per day."),
			"est_bytes_per_30d": numOut("Estimated compressed bytes per 30 days — the number to quote when proposing a trim."),
		}
		if withServices {
			props["services"] = arrOf("Per-service breakdown, services without alert coverage first.", map[string]any{
				"service_name": strOut("Service name."),
				"rows":         intOut("Rows from this service."),
				"est_bytes":    numOut("Estimated compressed size."),
				"covered":      boolOut("Whether any alert rule watches this service. False is the trimming candidate."),
			})
		}
		return objOf("Ingest-versus-watched for this signal.", props)
	}

	usageReportOut = outSchema(map[string]any{
		"metrics": usageSignalOut(true),
		"logs":    usageSignalOut(true),
		"traces":  usageSignalOut(true),
		"window":  windowOut,
	}, "metrics", "logs", "traces")

	getTraceOut = outSchema(map[string]any{
		"trace_id":         strOut("The trace id queried."),
		"spans":            arrOf("Every span in the trace, across services.", spanItem),
		"attribute_labels": objOf("With an integration: its Messages view's label for each attribute key it shows as a column, e.g. iId: Invoice Id. Use the labels when explaining the trace.", nil),
	}, "trace_id", "spans")

	advisorOut = outSchema(map[string]any{
		"suggestions": arrOf("Findings the advisor currently stands behind, most valuable first.", map[string]any{
			"id":                  strOut("Suggestion id (uuid) — needed to accept or dismiss it in the UI."),
			"class":               strOut("Which evaluator produced it: T1-T6 (telemetry) or F1-F5 (alerting)."),
			"advisor":             strOut("telemetry | alerting."),
			"scope_kind":          strOut("What it is about: metric, service, attribute or rule."),
			"scope_id":            strOut("The thing itself — a metric name, a service, or a rule id."),
			"title":               strOut("The finding in one sentence."),
			"loss":                strOut("What is given up by acting. Quote this alongside the saving, never instead of it."),
			"snippet":             strOut("Ready-to-paste OTel collector config. Empty for alerting findings, where the change is inside Sluicio, and empty when snippet_unavailable explains why none could be written."),
			"snippet_target":      strOut("The collector version this snippet is written for. Collector configuration is not version-stable, so a snippet is only correct for the version named here. State it when you hand the config to someone."),
			"snippet_unavailable": strOut("Why there is no snippet, when the change cannot be expressed for the target collector version. The finding still stands - the cost it describes is real - but do not invent YAML in its place: a config that does not start is worse than none."),
			"evidence":            objOf("The counted facts behind the finding — volumes, last-consumed dates, firing counts.", nil),
			"weight":              intOut("Ranking key: estimated bytes/day for telemetry, firings for alerting."),
			"state":               strOut("open | accepted | verified | dismissed."),
			"first_seen_at":       strOut("When the advisor first made this finding (RFC3339) — how long it has been true."),
		}),
		"window_days": intOut("The observation window the findings were measured over. A number without its period is not evidence."),
	}, "suggestions")

	proposeOut = outSchema(map[string]any{
		"id":           strOut("The proposal's id (uuid)."),
		"state":        strOut("pending until a human decides. Nothing has changed yet."),
		"target_kind":  strOut("alert_rule (a check's settings), completion_rule (an existing completion rule), new_alert_rule, new_completion_rule or integration_settings."),
		"target_id":    strOut("The target's id (uuid)."),
		"target_label": strOut("The target's name, for quoting back to a human."),
		"changes": arrOf("The diff a reviewer sees: current value and proposed value per field.", map[string]any{
			"field":  strOut("The field being changed."),
			"before": map[string]any{"description": "The current value, snapshotted by the cell. null for a create."},
			"after":  map[string]any{"description": "The proposed value."},
		}),
		"rationale":  strOut("The reason you gave, shown verbatim to the reviewer."),
		"expires_at": strOut("When the proposal lapses if nobody decides (RFC3339)."),
		"created_at": strOut("When it was filed (RFC3339)."),
	}, "id", "state", "changes")
)

// structuredResult parses a tool's payload for the structuredContent
// field of a tools/call result.
//
// It insists on a JSON object because the spec requires structuredContent
// to be one, and because every endpoint behind this catalogue returns an
// envelope object today. If one ever stops, this fails loudly at the call
// rather than shipping a payload that contradicts the declared schema —
// a client that validates would reject it anyway, and an error naming the
// tool is far easier to act on than a schema violation deep in a client.
func structuredResult(name, body string) (map[string]any, error) {
	var out map[string]any
	if err := json.Unmarshal([]byte(body), &out); err != nil {
		return nil, fmt.Errorf("%s: cell-api returned a payload that is not a JSON object, "+
			"which contradicts this tool's declared output schema: %w", name, err)
	}
	return out, nil
}

// listProposalsOut describes the agent's own queue (issue #10).
//
// The states matter more than the fields: an agent that cannot tell
// "already pending" from "a human rejected this" will re-file the
// second kind, which spends a reviewer's attention on a decision they
// already made.
var listProposalsOut = outSchema(map[string]any{
	"proposals": arrOf("Proposals filed against this org, newest first.", map[string]any{
		"id":                strOut("Proposal id (uuid)."),
		"target_kind":       strOut("alert_rule (a check's settings), completion_rule (an existing completion rule), new_alert_rule, new_completion_rule, integration_settings, service_links, system_links, schema_alias (a message type in the telemetry should be read as a schema from a registry) or service_schema (a schema from a registry should be set on a service)."),
		"batch_id":          strOut("The batch it was filed in with others, reviewed together. Absent for a proposal filed on its own."),
		"target_id":         strOut("The thing it changes, or where a create goes (the integration of a new completion rule). ABSENT for a new health check."),
		"target_label":      strOut("Human-readable name of the target, or of what would be created."),
		"rationale":         strOut("Why it was proposed, shown verbatim to the reviewer."),
		"state":             strOut("pending | approved | rejected | expired | superseded. Only pending awaits a decision; re-filing something rejected wastes the reviewer's attention."),
		"proposed_by_kind":  strOut("service_account, user, or cell for what Sluicio found by itself, such as where a registry's schemas belong."),
		"proposed_by_label": strOut("Who or what filed it."),
		"changes": arrOf("What it would change: field, before and after. For schema_alias, after is {value, schema_id, schema}; for service_schema it is {service, direction, schema_id, schema, version}.", map[string]any{
			"field": strOut("The setting."),
		}),
		"dedup_key":         strOut("Identifies what a CREATE proposal would create. An identical pending proposal is refused as a duplicate."),
		"expires_at":        strOut("When it stops being reviewable (RFC3339)."),
		"created_at":        strOut("When it was filed (RFC3339)."),
	}),
})

// proposeBatchOut is a filed batch.
var proposeBatchOut = outSchema(map[string]any{
	"batch_id":  strOut("The batch (uuid). Its items are pending until a human approves or rejects the batch, or each item."),
	"proposals": arrOf("The items, as filed, in order.", nil),
}, "batch_id", "proposals")

// completionDryRunOut is what a draft completion rule would have made of
// the stored traces.
var completionDryRunOut = outSchema(map[string]any{
	"from":               strOut("Start of the window (RFC3339)."),
	"to":                 strOut("End of the window, now (RFC3339)."),
	"traces":             intOut("Traces the rule would follow: those carrying its start span, or every trace of the services without one."),
	"traces_on_services": intOut("Every trace of the integration's services in the window, in the environments the rule covers. traces 0 of many means no trace carries the start span."),
	"completed":          intOut("Traces that reached every stage."),
	"pending":            intOut("Traces still within the timeout of the stage they wait at."),
	"delayed":            intOut("Traces past the timeout of a stage they did not reach: what the rule would alert on."),
	"reached_stage":      map[string]any{"type": "array", "items": map[string]any{"type": "integer"}, "description": "Per stage, how many traces reached it."},
	"delayed_at_stage":   map[string]any{"type": "array", "items": map[string]any{"type": "integer"}, "description": "Per stage, how many traces are delayed there."},
	"delayed_samples": arrOf("Up to 10 delayed traces.", map[string]any{
		"trace_id":         strOut("The trace; pass to sluicio_get_trace."),
		"stage":            intOut("The 1-based stage it waits at."),
		"waiting_for":      strOut("The span(s) it has not reached."),
		"stage_started_at": strOut("When that stage's clock started (RFC3339)."),
	}),
}, "traces", "traces_on_services", "completed", "pending", "delayed")

// integrationCandidatesOut describes groupings derived from the call
// graph, deliberately labelled as candidates rather than conclusions.
var integrationCandidatesOut = outSchema(map[string]any{
	"candidates": arrOf("Groups of services that call each other and belong to no integration.", map[string]any{
		"services":        strArr("The service names in this group, sorted."),
		"internal_traces": intOut("Traces observed on hops INSIDE the group. This is the evidence the grouping exists; cite it in a rationale."),
		"confirmed_dependencies": arrOf("Dependencies in the group that no trace shows and a person confirmed in the schema topology. Evidence in their own right when internal_traces is 0.", map[string]any{
			"source": strOut("The service that sends."), "target": strOut("The service that receives."), "schemas": strArr("The message types between them."),
		}),
		"dedup_key": strOut("Matches what a create proposal for this grouping would use, so you can check sluicio_list_proposals before filing."),
	}),
	"unassigned_services": intOut("How many services belong to no integration at all. Lets you tell 'nothing to suggest' from 'nothing left to assign'."),
	"skipped_oversized": arrOf("Groupings too large to be useful, usually a hub service chaining unrelated flows together. Reported so a cap does not read as 'nothing else to find'.", map[string]any{
		"services":        strArr("The service names in the oversized component."),
		"internal_traces": intOut("Traces on hops inside it."),
	}),
	"partitions": arrOf("Services that look like several flows: an attribute splits their messages, one value per message, into a handful of parts. Each value is a candidate integration.", map[string]any{
		"service":            strOut("The service, e.g. a Node-RED runtime."),
		"attribute":          strOut("The span attribute that splits it, e.g. node_red.flow.id."),
		"coverage":           numOut("Share of the service's messages carrying the attribute."),
		"values_per_message": numOut("~1 for a partition: each message is in one part."),
		"named_as_flow":      boolOut("The attribute's name says flow, route, integration, pipeline or similar. When false, judge whether it names a flow or is a property of the message."),
		"in_integrations":    strArr("Integrations the service already belongs to; splitting a catch-all integration is the usual case."),
		"values": arrOf("One per part, busiest first.", map[string]any{
			"value":       strOut("The attribute value: one proposed integration."),
			"messages":    intOut("Messages carrying it in the window."),
			"failed":      intOut("Of those, failed."),
			"first_seen":  strOut("First seen in the window (RFC3339)."),
			"last_seen":   strOut("Last seen in the window (RFC3339)."),
			"integration": strOut("An integration already selecting exactly this value on this service, if any."),
		}),
	}),
})

// ── configuration: checks, completion rules, routing, proposals ─────────

// ruleItem is an alert rule as GET /alert-rules returns it.
var ruleItem = map[string]any{
	"id":                   strOut("Rule id (uuid): pass to sluicio_get_alert_rule, sluicio_backtest_rule or sluicio_propose_check_tuning."),
	"name":                 strOut("Display name."),
	"severity":             strOut("info | warning | critical."),
	"enabled":              boolOut("Whether it is evaluated."),
	"signal":               strOut("metric, log or trace."),
	"spec":                 objOf("Metric check: metric_name, aggregation, operator, threshold, for_window, attrs, split_by.", nil),
	"log_spec":             objOf("Log check: min_severity, body_contains, attrs, threshold, window_seconds, comparison.", nil),
	"trace_error_spec":     objOf("Failed-trace check: threshold, window_seconds, attrs.", nil),
	"trace_attribute_spec": objOf("Span-attribute check: threshold, window_seconds, attrs.", nil),
	"trace_volume_spec":    objOf("Low-traffic check: fires below threshold traces in window_seconds.", nil),
	"trace_latency_spec":   objOf("Latency check: threshold_ms, window_seconds, aggregation p95 | max.", nil),
	"integration_id":       strOut("Bound integration (uuid), when the check is on one."),
	"service_name":         strOut("Bound service, when the check is on one."),
	"system_id":            strOut("Bound system (uuid), when the check is on one."),
	"channel_ids":          strArr("The check's own channels. Empty means its notification profile decides; delivery says which."),
	"runbook":              strOut("What to do when it fires."),
	"environment_mode":     strOut("each (one evaluation per environment) or only (the listed environments)."),
	"environments":         strArr("The environments of environment_mode only."),
	"resolve_mode":         strOut("auto (resolves itself) or manual (fires until acknowledged)."),
}

// deliveryItem is where a check's firings go, resolved now.
var deliveryItem = objOf("Where its firings go: its own channels, or the notification profile that applies to it.", map[string]any{
	"via":          strOut("channels (its own), profile, or none (no channels of its own and no profile: nothing is sent)."),
	"profile_id":   strOut("The profile that routes it, when via is profile."),
	"profile_name": strOut("That profile's name."),
	"channel_ids":  strArr("The channels a firing is sent to."),
	"restricted":   boolOut("The profile applies to some environments only; a firing in another goes to the next profile down."),
})

var ruleStateItem = objOf("Where the rule stands now.", map[string]any{
	"state":             strOut("firing | ok | no_data | disabled. no_data: a metric check whose last evaluation found nothing in its scope (wrong metric, service or environment, or a source that stopped); it cannot fire until it finds data. A check not evaluated yet reads ok."),
	"firing_instances":  intOut("Open firings (one per environment or split value)."),
	"firing_since":      strOut("When the oldest open firing started (RFC3339)."),
	"last_evaluated_at": strOut("When the engine last looked at it, when known (RFC3339)."),
	"value":             numOut("The last value a metric check read."),
})

var (
	listAlertRulesOut = outSchema(map[string]any{
		"rules":    arrOf("Alert rules, visibility-filtered. Health checks are those bound to an integration, service or system.", ruleItem),
		"states":   objOf("Rule id → its state now (state, firing_instances, firing_since, last_evaluated_at, value).", nil),
		"delivery": objOf("Rule id → where its firings go (via, profile_id, profile_name, channel_ids, restricted).", nil),
	}, "rules")

	getAlertRuleOut = outSchema(func() map[string]any {
		props := map[string]any{"state": ruleStateItem, "delivery": deliveryItem}
		for k, v := range ruleItem {
			props[k] = v
		}
		return props
	}(), "id")

	completionStageItem = map[string]any{
		"spans": arrOf("The spans this stage waits for.", map[string]any{
			"service":   strOut("The service that must emit it; absent means any member service."),
			"span_name": strOut("The span name, matched exactly."),
		}),
		"require":         strOut("any (one of the spans completes the stage) or all (every one must arrive)."),
		"timeout_seconds": intOut("This stage's SLA, from the previous stage's span. 0 inherits default_timeout_seconds."),
	}

	listCompletionRulesOut = outSchema(map[string]any{
		"rules": arrOf("The integration's trace-completion rules.", map[string]any{
			"id":                      strOut("Rule id (uuid)."),
			"name":                    strOut("Display name."),
			"severity":                strOut("info | warning | critical."),
			"enabled":                 boolOut("Whether it is evaluated."),
			"start_span_name":         strOut("A trace carrying this span is one of the integration's messages and is evaluated. Empty evaluates every trace."),
			"stages":                  arrOf("The ordered stages a message must reach.", completionStageItem),
			"default_timeout_seconds": intOut("Timeout of a stage that sets none."),
			"channel_ids":             strArr("The rule's own channels. Empty means the integration's notification profile decides."),
			"environment_mode":        strOut("each (messages of every environment) or only (the listed environments)."),
			"environments":            strArr("The environments of environment_mode only; \"@production\" stands for every production environment."),
			"delivery":                deliveryItem,
		}),
	}, "rules")

	delayedMessagesOut = outSchema(map[string]any{
		"firings": arrOf("Delayed messages, newest first.", map[string]any{
			"trace_id":         strOut("The message (trace); pass to sluicio_get_trace."),
			"rule_id":          strOut("The completion rule that flagged it."),
			"rule_name":        strOut("Its name."),
			"severity":         strOut("info | warning | critical."),
			"stage":            intOut("The 1-based stage it is stuck at; 0 for an old firing, meaning the last stage."),
			"waiting_for":      strOut("The span(s) it had not reached, e.g. \"wms-loader: Step.Send\"."),
			"state":            strOut("firing (still delayed) or resolved (it arrived late)."),
			"started_at":       strOut("When it was flagged (RFC3339)."),
			"trace_started_at": strOut("When the stage's clock started (RFC3339)."),
			"ended_at":         strOut("When the missing span arrived, if it did (RFC3339)."),
			"handled_at":       strOut("When someone marked it handled (RFC3339)."),
			"summary":          strOut("Human-readable description."),
			"environment":      strOut("The environment of the delayed message. Absent on firings from before v0.11.208."),
		}),
	}, "firings")

	notificationRoutingOut = outSchema(map[string]any{
		"channels": arrOf("Notification channels, without credentials, URLs or addresses.", map[string]any{
			"id":               strOut("Channel id (uuid): what a check's channel_ids names."),
			"name":             strOut("Display name."),
			"kind":             strOut("email | slack | webhook | pagerduty."),
			"destination_host": strOut("The host a webhook or Slack channel posts to."),
			"recipients":       intOut("How many addresses an e-mail channel sends to."),
			"recent_failures":  intOut("Deliveries that failed lately; a channel with failures may reach no one."),
			"last_failure_at":  strOut("The last failed delivery (RFC3339)."),
		}),
		"notification_profiles": arrOf("Profiles: which channels a check without its own channel_ids reaches.", map[string]any{
			"id":               strOut("Profile id (uuid)."),
			"name":             strOut("Display name."),
			"is_default":       boolOut("The org default, used when nothing else applies."),
			"team_id":          strOut("The team that owns it; absent for org-wide."),
			"channel_ids":      strArr("Channels it sends to."),
			"environment_mode": strOut("any, only or except."),
			"environments":     strArr("The environments of only or except."),
		}),
		"routing": strOut("How a firing picks its channels."),
	}, "channels")

	spanNamesOut = outSchema(map[string]any{
		"span_names": strArr("Span names, most frequent first."),
		"services":   strArr("The integration's member services with traffic in the window."),
	}, "span_names")

	metricLabelValuesOut = outSchema(map[string]any{
		"key": strOut("The attribute key asked for."),
		"values": arrOf("Values, most frequent first.", map[string]any{
			"value":  strOut("The attribute value."),
			"events": intOut("Points carrying it in the window."),
		}),
	}, "values")

	backtestOut = outSchema(map[string]any{
		"firings":          intOut("How many separate times the check would have fired."),
		"episodes":         arrOf("Each stretch it would have been firing.", map[string]any{"environment": strOut("The environment, when the check runs per environment."), "start": strOut("First breached look (RFC3339)."), "end": strOut("Last breached look (RFC3339)."), "peak": numOut("The value furthest past the threshold.")}),
		"points":           intOut("Looks taken."),
		"points_with_data": intOut("Looks that found data."),
		"breached_points":  intOut("Looks that breached."),
		"min":              numOut("Lowest value read."),
		"max":              numOut("Highest value read."),
		"window_seconds":   intOut("The window each look reads."),
		"step_seconds":     intOut("Time between looks; a breach shorter than this can be missed."),
		"from":             strOut("Start of the period (RFC3339)."),
		"to":               strOut("End of the period (RFC3339)."),
		"note":             strOut("What a dry run does not model."),
		"warning":          strOut("Why the check read no data at all, when the cause is its scope: the integration's members and metric sources never report the metric, or its conditions exclude every point. Fix the scope before tuning a threshold."),
	}, "firings")

	proposalOptionsOut = outSchema(map[string]any{
		"proposal_kinds":        arrOf("What can be proposed.", map[string]any{"kind": strOut("target_kind on the wire."), "target": strOut("What target_id names."), "fields": strArr("The fields a change may set."), "about": strOut("How to fill it.")}),
		"check_types":           arrOf("Check types and their spec fields and allowed values.", nil),
		"severities":            strArr("Allowed severities."),
		"attribute_filter":      objOf("Shape and operators of attrs filters.", nil),
		"matcher_operators":     strArr("Operators an integration matcher may use."),
		"source":                objOf("Signals and origin kinds of a metric or log source.", nil),
		"completion_rule":       objOf("Fields of a completion rule and its stages.", nil),
		"channels":              arrOf("Channels a check may name in channel_ids.", nil),
		"notification_profiles": arrOf("Notification profiles.", nil),
	}, "proposal_kinds")
)

// spanItem is one span as sluicio_get_trace returns it, shared with the
// spans sluicio_search_traces attaches.
var spanItem = map[string]any{
	"span_id":             strOut("Span id (hex)."),
	"span_name":           strOut("Operation name."),
	"span_kind":           strOut("OTel span kind: server, client, producer, consumer, internal."),
	"service_name":        strOut("The service that emitted the span."),
	"timestamp":           strOut("Span start (RFC3339)."),
	"duration_ms":         numOut("Span duration in milliseconds."),
	"status_code":         strOut("OTel status: unset, ok or error."),
	"status_message":      strOut("Error detail when the span failed."),
	"span_attributes":     objOf("Span-level attributes.", nil),
	"resource_attributes": objOf("Resource-level attributes.", nil),
	"events": arrOf("What the span recorded while it ran, oldest first. An event named 'exception' carries exception.type, exception.message and exception.stacktrace: read it first when a span failed. Long values may end in a '[truncated]' marker. Absent when none were stored.", map[string]any{
		"timestamp":  strOut("When the event happened (RFC3339)."),
		"name":       strOut("Event name; 'exception' for a recorded exception."),
		"attributes": objOf("The event's attributes.", nil),
	}),
	"events_total": intOut("Events the span carried before truncation at ingest. More than len(events) means some were dropped."),
	"schema": objOf("The type of message the span received or sent. Absent when it names none.", map[string]any{
		"id":        strOut("The schema in the catalogue; absent for a type that is not in it."),
		"name":      strOut("Its name in the catalogue."),
		"direction": strOut("in (received), out (sent) or handles."),
		"value":     strOut("The type as the span carries it."),
	}),
	"payload_links": arrOf("The span's links to a payload, one per configured link attribute it carries. Sluicio does not fetch them: hand the url to the person asking.", map[string]any{
		"attribute": strOut("The span attribute, e.g. io.payload.url."),
		"label":     strOut("What the organization calls it, e.g. Payload."),
		"url":       strOut("The address. Absent when the value is not one (then only value is set)."),
		"value":     strOut("The attribute's value as recorded."),
	}),
}

// messageColumnItem is one column of an integration's Messages view.
var messageColumnItem = map[string]any{
	"kind":  strOut("attribute (read from the telemetry) or builtin (a fixed field such as the service or the status)."),
	"key":   strOut("The attribute key as the telemetry carries it, e.g. iId; for a builtin, its id."),
	"label": strOut("What the column is called in the view, e.g. Invoice Id."),
}
