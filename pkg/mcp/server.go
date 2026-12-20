// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//
// Package mcp is the transport-agnostic core of Sluicio's MCP server: the
// curated tool catalogue + JSON-RPC 2.0 message handling. It is a thin
// client over the cell-api REST surface (/api/v1), authenticated with a
// Sluicio Bearer token.
//
// The catalogue is read-only with one deliberate exception: an agent may
// FILE a proposal (a reviewable change request) but never apply one. Every
// tool is annotated so a client knows which is which — see
// readOnlyAnnotations / proposeAnnotations. Two transports embed it:
//
//   - services/cell-mcp (stdio)         — local, for Claude Desktop classic etc.
//   - cell-api  POST /api/v1/mcp (HTTP) — remote, served on the same URL as the
//     app behind the existing reverse proxy + Bearer auth + RBAC.
//
// HandleMessage processes one JSON-RPC message and returns the response bytes
// (nil for notifications), so both transports just frame messages and call it.
package mcp

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// ViaHeader carries the loopback marker described on Server.ViaToken.
const ViaHeader = "X-Sluicio-Via-Token"

const (
	// LatestProtocol is the newest MCP revision this server implements —
	// what an initialize with no version, or an unrecognised one, gets
	// back. It is the revision that introduced structured tool output.
	LatestProtocol = "2025-06-18"
	serverName     = "sluicio-mcp"
	serverVersion  = "0.4.0"
)

// SupportedProtocols are the revisions we will speak, newest first.
//
// Echoing whatever the client asked for — the previous behaviour — is a
// quiet lie: it claims support for revisions that may not exist yet, and
// a client is entitled to take the answer at face value and use features
// we have never implemented. The spec's rule is the honest one: agree if
// we can, otherwise name what we do speak and let the client decide.
//
// 2024-11-05 stays in the list because local clients pinned to it are
// still common, and nothing in the catalogue needs a newer revision to
// be useful — tool annotations and output schemas are additive fields an
// older client simply ignores.
var SupportedProtocols = []string{"2025-06-18", "2025-03-26", "2024-11-05"}

// SupportsProtocol reports whether this server speaks a revision.
func SupportsProtocol(v string) bool {
	for _, p := range SupportedProtocols {
		if p == v {
			return true
		}
	}
	return false
}

// Server holds the connection config for one MCP session. BaseURL is the
// cell-api base (e.g. https://host or http://127.0.0.1:8081); Auth is the full
// Authorization header value (e.g. "Bearer con_sa_…").
type Server struct {
	BaseURL string
	Auth    string
	HTTP    *http.Client
	// ViaToken marks loopback requests as agent-originated so cell-api can
	// record "via: mcp" in the audit log.
	//
	// It is a per-process secret rather than a fixed header value on
	// purpose. Provenance in a compliance record has to be unforgeable:
	// a plain "X-Sluicio-Via: mcp" header could be set by any client,
	// letting a caller either disguise its own writes as an agent's or
	// dress an agent's up as its own. cell-api generates this at startup,
	// hands it to the in-process MCP endpoint, and trusts the marker only
	// when the value matches. Empty = don't send it, which is correct for
	// the stdio transport: those calls arrive over the ordinary API and
	// have no privileged claim to make.
	ViaToken string
	tools    []tool
}

// NewServer builds a Server for the given cell-api base URL + Authorization
// header value.
func NewServer(baseURL, auth string) *Server {
	s := &Server{
		BaseURL: strings.TrimRight(baseURL, "/"),
		Auth:    strings.TrimSpace(auth),
		HTTP:    &http.Client{Timeout: 30 * time.Second},
	}
	s.tools = buildTools(s)
	return s
}

// ── JSON-RPC 2.0 ───────────────────────────────────────────────────────

type rpcRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

// HandleMessage processes one JSON-RPC message and returns the marshalled
// response, or nil for a notification (no id) / unparseable frame.
func (s *Server) HandleMessage(raw []byte) []byte {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 {
		return nil
	}
	var req rpcRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		return nil
	}
	isNotification := len(req.ID) == 0
	resp := rpcResponse{JSONRPC: "2.0", ID: req.ID}
	switch req.Method {
	case "initialize":
		resp.Result = s.initialize(req.Params)
	case "ping":
		resp.Result = map[string]any{}
	case "tools/list":
		resp.Result = map[string]any{"tools": s.toolList()}
	case "tools/call":
		resp.Result = s.callTool(req.Params)
	default:
		if isNotification {
			return nil
		}
		resp.Error = &rpcError{Code: -32601, Message: "method not found: " + req.Method}
	}
	if isNotification {
		return nil
	}
	out, err := json.Marshal(resp)
	if err != nil {
		return nil
	}
	return out
}

func (s *Server) initialize(params json.RawMessage) map[string]any {
	// Agree on the client's revision when we speak it; otherwise answer
	// with our newest and let the client decide whether to continue.
	proto := LatestProtocol
	var p struct {
		ProtocolVersion string `json:"protocolVersion"`
	}
	if json.Unmarshal(params, &p) == nil && SupportsProtocol(p.ProtocolVersion) {
		proto = p.ProtocolVersion
	}
	return map[string]any{
		"protocolVersion": proto,
		// The catalogue is fixed at build time, so there is nothing to
		// notify about — say so rather than leaving a client to poll.
		"capabilities": map[string]any{"tools": map[string]any{"listChanged": false}},
		"serverInfo":   map[string]any{"name": serverName, "version": serverVersion},
		"instructions": "Access to a Sluicio monitoring cell. Report on integration/service/system health, errors, alerts, logs, metrics, and traces/messages — everything is filtered by the token's RBAC scope. You cannot change any monitoring configuration directly. You MAY propose a tuning change to an existing alert rule (sluicio_propose_check_tuning); that files a reviewable request which a human approves or rejects, and only their approval applies it. Check sluicio_list_proposals before filing, so you do not re-file something already pending or already rejected. Propose only when you can cite what you observed, and say so in the rationale.",
	}
}

// ── tools ──────────────────────────────────────────────────────────────

type tool struct {
	Name        string
	Description string
	Schema      map[string]any
	Call        func(args map[string]any) (string, error)
	// Annotations overrides the read-only set. Non-nil only for tools
	// that write — inheriting "safe to call" would be a lie to the
	// client, and the guard test fails any writer that forgets.
	Annotations map[string]any
	// Output declares the RESULT shape (see output.go). Required on
	// every tool — TestEveryToolDeclaresAnOutputSchema fails a new one
	// that ships without it, because a catalogue where some tools
	// describe their output and others don't is worse than neither: an
	// agent can't tell "no schema" from "no such field".
	Output map[string]any
}

// readOnlyAnnotations are attached to every tool in the catalogue.
//
// The whole surface is read-only by construction: each tool is a GET
// against cell-api, and the single POST (messages/search) is a search
// with a body too complex for a query string, not a mutation. Declaring
// that lets a client show the catalogue as safe and skip per-call
// confirmation prompts — the difference between an agent that can
// answer a question in one turn and one that asks permission 17 times.
//
// If a tool that MUTATES is ever added — the proposal primitive in the
// agent design is the obvious candidate — it must carry its own
// annotations rather than inherit these.
// TestToolsAdvertiseReadOnlyAndAreReadOnly guards that by failing any
// tool that reaches cell-api by a writing verb while claiming to be
// read-only.
var readOnlyAnnotations = map[string]any{
	"readOnlyHint": true,
	// No environment change, so "destructive" is vacuous — state it
	// anyway; the spec's default for destructiveHint is true.
	"destructiveHint": false,
	// Repeating a read costs nothing beyond the query.
	"idempotentHint": true,
	// Closed world: everything is scoped to this cell and the caller's
	// RBAC, never the open internet.
	"openWorldHint": false,
}

func (s *Server) toolList() []map[string]any {
	out := make([]map[string]any, len(s.tools))
	for i, t := range s.tools {
		ann := t.Annotations
		if ann == nil {
			ann = readOnlyAnnotations
		}
		out[i] = map[string]any{
			"name":        t.Name,
			"description": t.Description,
			"inputSchema": t.Schema,
			"annotations": ann,
		}
		if t.Output != nil {
			out[i]["outputSchema"] = t.Output
		}
	}
	return out
}

// proposeAnnotations describe a tool that FILES a change request. It
// writes — a row lands in the proposals table — so readOnlyHint is
// false and a client is right to confirm before calling it.
//
// destructiveHint is false all the same: a proposal changes no
// monitoring config on its own. It sits in a queue until a human with
// the rights to make that change approves it, and that is the whole
// point of the primitive. idempotentHint is false because each call
// files a new proposal (superseding any earlier pending one for the
// same target), not because repeats are dangerous.
var proposeAnnotations = map[string]any{
	"readOnlyHint":    false,
	"destructiveHint": false,
	"idempotentHint":  false,
	"openWorldHint":   false,
}

func (s *Server) callTool(params json.RawMessage) map[string]any {
	var p struct {
		Name      string         `json:"name"`
		Arguments map[string]any `json:"arguments"`
	}
	if err := json.Unmarshal(params, &p); err != nil {
		return toolError("invalid tools/call params")
	}
	for _, t := range s.tools {
		if t.Name == p.Name {
			text, err := t.Call(p.Arguments)
			if err != nil {
				return toolError(err.Error())
			}
			// The text block is the payload verbatim; every client can
			// read it, including ones predating structured output.
			res := map[string]any{"content": []map[string]any{{"type": "text", "text": text}}}
			if t.Output != nil {
				structured, sErr := structuredResult(t.Name, text)
				if sErr != nil {
					return toolError(sErr.Error())
				}
				res["structuredContent"] = structured
			}
			return res
		}
	}
	return toolError("unknown tool: " + p.Name)
}

func toolError(msg string) map[string]any {
	return map[string]any{"isError": true, "content": []map[string]any{{"type": "text", "text": msg}}}
}

func objSchema(props map[string]any, required ...string) map[string]any {
	if props == nil {
		props = map[string]any{}
	}
	out := map[string]any{"type": "object", "properties": props}
	if len(required) > 0 {
		out["required"] = required
	}
	return out
}

func strProp(desc string) map[string]any {
	return map[string]any{"type": "string", "description": desc}
}

// get performs an authenticated GET against the cell-api and returns the body.
func (s *Server) get(path string, query url.Values) (string, error) {
	if s.Auth == "" {
		return "", fmt.Errorf("no Sluicio token configured")
	}
	u := s.BaseURL + path
	if len(query) > 0 {
		u += "?" + query.Encode()
	}
	req, err := http.NewRequest(http.MethodGet, u, nil)
	if err != nil {
		return "", err
	}
	return s.do(req)
}

// post performs an authenticated POST of a JSON body and returns the response.
func (s *Server) post(path string, query url.Values, body any) (string, error) {
	if s.Auth == "" {
		return "", fmt.Errorf("no Sluicio token configured")
	}
	u := s.BaseURL + path
	if len(query) > 0 {
		u += "?" + query.Encode()
	}
	b, err := json.Marshal(body)
	if err != nil {
		return "", err
	}
	req, err := http.NewRequest(http.MethodPost, u, bytes.NewReader(b))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	return s.do(req)
}

// do sets the auth + accept headers, executes the request, and returns the body
// (mapping 401 and other 4xx/5xx to errors).
func (s *Server) do(req *http.Request) (string, error) {
	req.Header.Set("Authorization", s.Auth)
	req.Header.Set("Accept", "application/json")
	if s.ViaToken != "" {
		req.Header.Set(ViaHeader, s.ViaToken)
	}
	resp, err := s.HTTP.Do(req)
	if err != nil {
		return "", fmt.Errorf("request failed: %w", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 4*1024*1024))
	if resp.StatusCode == http.StatusUnauthorized {
		return "", fmt.Errorf("401 unauthorized — check the token")
	}
	if resp.StatusCode >= 400 {
		return "", fmt.Errorf("cell-api %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	return string(body), nil
}

func argStr(args map[string]any, key string) string {
	if args == nil {
		return ""
	}
	if v, ok := args[key].(string); ok {
		return strings.TrimSpace(v)
	}
	return ""
}

// rangeArg builds a ?range= query from the window arg, falling back to def when
// unspecified. A generous default (24h) matters for low-frequency integrations:
// a 1h window misses sporadic traffic and reads to the model as "no traffic".
func rangeArg(args map[string]any, def string) url.Values {
	w := argStr(args, "window")
	if w == "" {
		w = def
	}
	return url.Values{"range": {w}}
}

// envProp is the optional environment argument (#40) of the tools that
// read an integration.
var envProp = strProp(`Read one environment only, e.g. "production". "@production" reads every environment with the production role, "(none)" telemetry with no environment. Omit for all environments. For logs, applies when scoped to an integration.`)

// envArg passes the environment argument through as ?env=.
func envArg(q url.Values, args map[string]any) {
	if v := argStr(args, "environment"); v != "" {
		q.Set("env", v)
	}
}

func argBool(args map[string]any, key string, def bool) bool {
	if args != nil {
		if v, ok := args[key].(bool); ok {
			return v
		}
	}
	return def
}

func argInt(args map[string]any, key string, def int) int {
	if args != nil {
		switch v := args[key].(type) {
		case float64:
			return int(v)
		case int:
			return v
		}
	}
	return def
}

// buildTools is the curated, read-only tool catalogue.
func buildTools(s *Server) []tool {
	return append([]tool{
		// Start here. One call that answers "what am I looking at, and is
		// anything wrong?" — listed first because an agent reads the
		// catalogue top-down and this is the cheapest useful opening move.
		{Name: "sluicio_cell_brief", Output: cellBriefOut, Description: "START HERE for orientation. One call returning the cell's shape and current state: the organisation and environment name, counts of integrations / systems / services (with how many are unhealthy, erroring or quiet), everything firing RIGHT NOW worst-first — each with its runbook when the rule has one — services carrying traffic that no alert rule watches, and how many agent proposals await review. Deliberately compact: it is an orientation call, not a data dump, so long lists are capped and counted. Follow up with sluicio_health for why something is unhealthy, or sluicio_search_traces / sluicio_search_logs to investigate. Everything is filtered to what your token may see.", Schema: objSchema(map[string]any{
			"window": strProp("Time window the counts cover, e.g. 1h, 24h, 7d. Default 24h."),
		}),
			Call: func(a map[string]any) (string, error) { return s.get("/api/v1/cell-brief", rangeArg(a, "24h")) }},

		{Name: "sluicio_list_integrations", Output: listIntegrationsOut, Description: "List the org's integrations with their rolled-up health status (ok/errors/unhealthy/quiet), traffic/error counts, and the status in each environment the integration runs in (production, test, …). Pass environment to read every integration in one environment only.", Schema: objSchema(map[string]any{
			"window":      strProp("Time window, e.g. 1h, 24h. Default 1h."),
			"environment": envProp,
		}),
			Call: func(a map[string]any) (string, error) {
				q := rangeArg(a, "1h")
				q.Set("environments", "1")
				envArg(q, a)
				return s.get("/api/v1/integrations", q)
			}},
		{Name: "sluicio_list_services", Output: listServicesOut, Description: "List discovered services with their TRAFFIC (trace + error counts), last-seen, and health over a time window (default 24h). This is the source of truth for whether a service has traffic — if a service shows zero, widen `window` (e.g. 7d) before concluding it has none, since low-frequency integrations may be quiet within a short window.", Schema: objSchema(map[string]any{"window": strProp("Time window, e.g. 1h, 24h, 7d. Default 24h."), "environment": envProp}),
			Call: func(a map[string]any) (string, error) {
				q := rangeArg(a, "24h")
				envArg(q, a)
				return s.get("/api/v1/services", q)
			}},
		// An agent could file proposals but never see its own queue, so
		// "check what is already filed before filing" was impossible and
		// the inbox filled with the same suggestion every run (issue
		// #10, design problem 2). Read-only and RBAC-scoped like
		// everything else.
		{Name: "sluicio_list_proposals", Output: listProposalsOut, Description: "List change proposals filed against this org, with their state (pending/approved/rejected/expired/superseded). Sluicio files some by itself: where a schema registry's message definitions match the telemetry, it suggests which schema a message type or a service has (target_kind schema_alias and service_schema), with the evidence in rationale. Call this BEFORE filing a proposal: an identical pending one is rejected as a duplicate, and re-proposing something a human already rejected wastes their attention. `state` filters; omit it to see everything.", Schema: objSchema(map[string]any{"state": strProp("Filter by state: pending, approved, rejected, expired, superseded.")}),
			Call: func(a map[string]any) (string, error) {
				q := url.Values{}
				if v := argStr(a, "state"); v != "" {
					q.Set("state", v)
				}
				return s.get("/api/v1/proposals", q)
			}},
		// The deterministic half of "propose an integration": the cell
		// works out WHICH services belong together from observed calls,
		// and the agent supplies the judgement — what the group is, which
		// matcher expresses it durably, and the rationale a reviewer reads.
		{Name: "sluicio_integration_candidates", Output: integrationCandidatesOut, Description: "Groups of services that talk to each other but belong to no integration, derived from the observed call graph over a window (default 7d). Each carries the traffic on hops inside the group, which is the evidence the grouping exists, and a dedup_key matching what a create proposal would use. These are candidates, not conclusions: decide what the group IS, whether a prefix matcher would survive tomorrow's service or explicit per-service matchers are safer, and whether a listed service really belongs. Also returns partitions: single services that look like several flows (Node-RED, Camel and other engines running many flows in one process), each with the attribute that splits its messages one value per message and the traffic per value; one integration per value would be service.name = <service> AND <attribute> = <value>. Those with named_as_flow first; for the others decide whether the attribute names a flow or is just a property of the message (a priority, a partner).", Schema: objSchema(map[string]any{"window": strProp("Time window, e.g. 24h, 7d, 30d. Default 7d.")}),
			Call: func(a map[string]any) (string, error) {
				return s.get("/api/v1/integration-candidates", rangeArg(a, "7d"))
			}},
		{Name: "sluicio_list_systems", Output: listSystemsOut, Description: "List systems (RabbitMQ, Kafka, etc.) — entities spanning member services — with rolled-up health.", Schema: objSchema(map[string]any{"environment": envProp}),
			Call: func(a map[string]any) (string, error) {
				q := url.Values{}
				envArg(q, a)
				return s.get("/api/v1/systems", q)
			}},
		{Name: "sluicio_get_system", Output: getSystemOut, Description: "Get one system by id, including its member services and their health, and its external links and those of its members.", Schema: objSchema(map[string]any{"id": strProp("The system id (uuid) from sluicio_list_systems."), "environment": envProp}, "id"),
			Call: func(a map[string]any) (string, error) {
				id := argStr(a, "id")
				if id == "" {
					return "", fmt.Errorf("id is required")
				}
				q := url.Values{}
				envArg(q, a)
				return s.get("/api/v1/systems/"+url.PathEscape(id), q)
			}},
		{Name: "sluicio_system_types", Output: systemTypesOut, Description: "List the system-types catalog (built-in + custom): detection prefixes and starter health checks per type.", Schema: objSchema(nil),
			Call: func(a map[string]any) (string, error) { return s.get("/api/v1/system-types", nil) }},
		{Name: "sluicio_list_schemas", Output: listSchemasOut, Description: "List the schema catalogue: the types of message the organization's services send and receive, each with the services that use it and in which direction. A schema is made by a person or discovered from a span attribute that names the message type (origin), in which case it says when it was last seen. Links say whether a person set them, the telemetry shows them, or both. The bodies are left out; use sluicio_get_schema for one. `query` filters on the name. Use it to find who produces and who consumes a message type.", Schema: objSchema(map[string]any{
			"query":       strProp("Only schemas whose name contains this, ignoring case."),
			"environment": strProp(`Only what was seen in this environment, e.g. "production". Schemas and links a person made have none and stay. Omit for all.`),
			"service":     strProp("Only schemas this service sends, receives or handles."),
		}),
			Call: func(a map[string]any) (string, error) {
				q := url.Values{"content": {"0"}}
				if v := argStr(a, "query"); v != "" {
					q.Set("q", v)
				}
				if v := argStr(a, "service"); v != "" {
					q.Set("service", v)
				}
				envArg(q, a)
				return s.get("/api/v1/schemas", q)
			}},
		{Name: "sluicio_get_schema", Output: getSchemaOut, Description: "Get one schema by id, with its body (empty for a discovered one nobody has described yet) and the services that use it.", Schema: objSchema(map[string]any{"id": strProp("The schema id (uuid) from sluicio_list_schemas."), "environment": envProp}, "id"),
			Call: func(a map[string]any) (string, error) {
				id := argStr(a, "id")
				if id == "" {
					return "", fmt.Errorf("id is required")
				}
				q := url.Values{}
				envArg(q, a)
				return s.get("/api/v1/schemas/"+url.PathEscape(id), q)
			}},
		{Name: "sluicio_schema_topology", Output: schemaTopologyOut, Description: "How messages move from schema to schema across services, also where the trace stops. steps: a service sent one schema while handling another, shown by the spans. dependencies: a service receives what another sends, each with a state and a reason. observed means a trace joins the two. assumed means no trace does and the evidence suggests it (same schema, same environment, received after it was sent, often the same queue or message id): present it as an assumption, never as a fact. confirmed means a person agreed. schemas marked unresolved have several senders and receivers and nothing to tell them apart. Use it when sluicio_get_trace ends at a service and you need to know where the message went next.", Schema: objSchema(map[string]any{
			"window":      strProp("Time window, e.g. 24h, 7d, 30d. Default 7d; the figures are kept for 31 days."),
			"environment": strProp("Only this environment, e.g. production. Omit for all."),
			"service":     strProp("Only the steps and dependencies of this service."),
		}),
			Call: func(a map[string]any) (string, error) {
				q := url.Values{}
				if v := argStr(a, "window"); v != "" {
					q.Set("range", v)
				}
				if v := argStr(a, "environment"); v != "" {
					q.Set("env", v)
				}
				if v := argStr(a, "service"); v != "" {
					q.Set("service", v)
				}
				return s.get("/api/v1/schema-topology", q)
			}},
		{Name: "sluicio_errors", Output: errorsOut, Description: "The 'in trouble' feed — integrations and systems with failing health checks + open errors, for triage.", Schema: objSchema(map[string]any{"window": strProp("Time window, e.g. 1h, 24h, 7d. Default 24h."), "environment": envProp}),
			Call: func(a map[string]any) (string, error) {
				q := rangeArg(a, "24h")
				envArg(q, a)
				return s.get("/api/v1/errors", q)
			}},
		{Name: "sluicio_health", Output: unhealthyOut, Description: "What's unhealthy and WHY. Integrations and systems that are unhealthy or in error right now, each GROUPED with the failing health checks (rule, severity, since when) and error services that explain it — e.g. 'INT002 is unhealthy because HTTP 5xx rate is critical on order-api'. Use this over sluicio_errors when you want the reason per entity, not a flat list. Current-state: firing checks aren't windowed; the window scopes only the error/traffic portion.", Schema: objSchema(map[string]any{"window": strProp("Time window for the error/traffic portion, e.g. 1h, 24h, 7d. Default 24h."), "environment": envProp}),
			Call: func(a map[string]any) (string, error) {
				q := rangeArg(a, "24h")
				envArg(q, a)
				return s.get("/api/v1/unhealthy", q)
			}},
		{Name: "sluicio_error_report", Output: unhealthyOut, Description: "Errors-since-<time> triage. Everything YOU'RE ALLOWED TO SEE (access-scoped to your token) that is erroring or unhealthy since a given time — default the last 24h, i.e. 'since yesterday' — each grouped with the failing health check(s) (rule, severity, since when) that make it unhealthy, plus the error services. This is the tool for questions like 'give me all errors since yesterday and the health check causing the unhealthy state'. Same current-state semantics as sluicio_health: firing checks reflect NOW; `since` scopes the error/traffic portion.", Schema: objSchema(map[string]any{"since": strProp("How far back to look — e.g. '24h' (since yesterday, the default), '2d', '7d', or an absolute 'from/to' ISO range like '2026-07-01T00:00:00Z/2026-07-02T00:00:00Z'."), "environment": envProp}),
			Call: func(a map[string]any) (string, error) {
				since := argStr(a, "since")
				if since == "" {
					since = argStr(a, "window")
				}
				if since == "" {
					since = "24h"
				}
				q := url.Values{"range": {since}}
				envArg(q, a)
				return s.get("/api/v1/unhealthy", q)
			}},
		{Name: "sluicio_digest", Output: digestOut, Description: "The since-last-visit digest: new services, detected collectors to set up, and integrations that started failing (RBAC-filtered).", Schema: objSchema(map[string]any{"environment": envProp}),
			Call: func(a map[string]any) (string, error) {
				q := url.Values{}
				envArg(q, a)
				return s.get("/api/v1/digest", q)
			}},
		{Name: "sluicio_metric_catalog", Output: metricCatalogOut, Description: "Search the metric catalog: each metric's current value, series count, and type. Optionally filter by a name query, scope to one service, or scope to one integration (its members' metrics plus its metric sources, such as its queue on a shared broker).", Schema: objSchema(map[string]any{
			"window": strProp("Time window, e.g. 1h, 24h. Default 1h."), "query": strProp("Substring to filter metric names by."), "service": strProp("Scope to a single service name."),
			"environment": envProp,
			"integration": strProp("Scope to an integration name: its members' metrics and its metric sources."),
		}),
			Call: func(a map[string]any) (string, error) {
				q := rangeArg(a, "24h")
				if v := argStr(a, "query"); v != "" {
					q.Set("q", v)
				}
				if v := argStr(a, "service"); v != "" {
					q.Set("service", v)
				}
				if v := argStr(a, "integration"); v != "" {
					q.Set("integration", v)
				}
				envArg(q, a)
				return s.get("/api/v1/metric-catalog", q)
			}},
		{Name: "sluicio_search_traces", Output: searchTracesOut, Description: "Search messages (traces) within a time window: by integration, by span attribute (an invoice id, an order number), by schema (the type of message), by service, errors-only, and/or an error-message substring. Attribute keys can be given as the telemetry names them (iId) or, with an integration, as its Messages view labels them (Invoice Id); sluicio_get_integration lists its message_columns. Each result carries the integration's column values under their labels (columns). With include_spans, the first 10 results also carry every span, so 'explain everything that happened to invoice 123' is one call. With an integration, each result also says whether the message is complete or waiting / delayed at which stage of the integration's trace-completion rules (completion). Each result carries payload_links: addresses of the message's payload (the file picked up, the invoice posted) from the organization's link attributes; and schemas: the types of message its services sent and received. Drill in further with sluicio_get_trace. NOTE: returns up to `limit` traces (default 100); a non-null next_cursor in the response means more match beyond the limit, so treat the count as a lower bound.", Schema: objSchema(map[string]any{
			"integration": strProp("Scope to one integration: its id, name or slug. Only its slice of its services' traffic is searched, and its column labels can be used as attribute keys."),
			"attributes": map[string]any{"type": "array", "description": "Span or resource attribute conditions, AND-ed. Each: {key, op, value}. key is the attribute name, or a column label of the integration. op is equals (default), not_equals, contains, not_contains, in (value a list or comma-separated), matches (regex), exists or not_exists. A negation means no span of the message satisfies the positive form.",
				"items": map[string]any{"type": "object", "properties": map[string]any{
					"key":   strProp("Attribute name (iId) or the integration's column label (Invoice Id)."),
					"op":    strProp("equals (default), not_equals, contains, not_contains, in, matches, exists, not_exists."),
					"value": map[string]any{"description": "The value to compare with; a list for in. Omit for exists and not_exists."},
				}, "required": []string{"key"}}},
			"service":       strProp("Scope to one service name (e.g. INT002)."),
			"schema":        strProp("Only messages where a step received or sent this schema: its name, as sluicio_list_schemas gives it. Only schemas seen in telemetry can match."),
			"query":         strProp("Substring to match against the error type: the recorded exception's type or the status message (e.g. 'timeout')."),
			"window":        strProp("Time window, e.g. 1h, 24h, 48h, 7d. Default 24h."),
			"environment":   envProp,
			"errors_only":   map[string]any{"type": "boolean", "description": "Only failed/error traces. Default true for a plain search, false when an integration, attributes or a schema are given, since a lookup is usually of a message that went through."},
			"all_traces":    map[string]any{"type": "boolean", "description": "With an integration whose completion rules name a start span, only the traces containing it are returned, as only those count as its messages (start_spans names it). Set true to search its other traces too, when a lookup finds nothing. Default false."},
			"include_spans": map[string]any{"type": "boolean", "description": "Attach every span of the first 10 results (as sluicio_get_trace returns them, limited to the integration's slice when one is given). Default false."},
			"limit":         map[string]any{"type": "integer", "description": "Max traces to return (1-1000). Default 100."},
		}),
			Call: s.searchTraces},
		{Name: "sluicio_get_integration", Output: getIntegrationOut, Description: "Get one integration by id: its matchers, member services with per-service health over the window, its metric and log sources (evidence from non-member services such as a broker's queue), tags, external links (runbook, console, repository), aggregate status, its health checks with where each stands now (health_checks: rules and states, as sluicio_list_alert_rules) and its trace-completion rules (completion_rules, as sluicio_list_completion_rules) and the schemas each member receives and sends (service_schemas). Use an id from sluicio_list_integrations.", Schema: objSchema(map[string]any{
			"id":          strProp("The integration id (uuid)."),
			"window":      strProp("Time window for the per-service stats, e.g. 1h, 24h. Default 24h."),
			"environment": envProp,
		}, "id"),
			Call: func(a map[string]any) (string, error) {
				id := argStr(a, "id")
				if id == "" {
					return "", fmt.Errorf("id is required")
				}
				q := rangeArg(a, "24h")
				envArg(q, a)
				raw, err := s.get("/api/v1/integrations/"+url.PathEscape(id), q)
				if err != nil {
					return "", err
				}
				// The checks and completion rules belong to the answer:
				// a count of failing checks says nothing about the ones
				// that are quiet, or whether a delayed message reaches
				// anyone.
				var payload map[string]any
				if json.Unmarshal([]byte(raw), &payload) != nil {
					return raw, nil
				}
				s.mergeInto(payload, "health_checks", "/api/v1/alert-rules", url.Values{"integration": {id}})
				s.mergeInto(payload, "completion_rules", "/api/v1/integrations/"+url.PathEscape(id)+"/completion-rules", nil)
				out, err := json.Marshal(payload)
				if err != nil {
					return raw, nil
				}
				return string(out), nil
			}},
		{Name: "sluicio_search_logs", Output: searchLogsOut, Description: "Search log events within a time window: free-text body match, OTLP severity floor (info≈9, warn≈13, error≈17, fatal≈21) or named levels, scope to a service or an integration's member services, and attribute predicates. Results are RBAC-filtered to what the token may see. Returns up to `limit` logs plus a next_cursor when more match.", Schema: objSchema(map[string]any{
			"query":        strProp("Case-insensitive substring of the log body."),
			"min_severity": map[string]any{"type": "integer", "description": "OTLP SeverityNumber floor; 17 = errors and worse. Omit for any severity."},
			"levels": map[string]any{"type": "array", "description": "Named levels to keep, OR-ed: any of debug, info, warn, error, fatal. Unlike min_severity it can skip a level, e.g. [\"warn\", \"fatal\"]. Omit for any level.",
				"items": map[string]any{"type": "string", "enum": []string{"debug", "info", "warn", "error", "fatal"}}},
			"service":     strProp("Scope to one service name."),
			"integration": strProp("Scope to an integration name — its member services."),
			"environment": envProp,
			"window":      strProp("Time window, e.g. 1h, 24h, 7d. Default 24h."),
			"attrs": map[string]any{"type": "array", "description": "Attribute predicates, AND-ed. Each: {key, op, value} with op one of eq, neq, contains, not_contains, starts_with, ends_with, gt, gte, lt, lte, exists.",
				"items": map[string]any{"type": "object"}},
			"limit": map[string]any{"type": "integer", "description": "Max logs to return (1-500). Default 100."},
		}),
			Call: func(a map[string]any) (string, error) {
				q := rangeArg(a, "24h")
				if v := argStr(a, "query"); v != "" {
					q.Set("q", v)
				}
				if v := argInt(a, "min_severity", 0); v > 0 {
					q.Set("min_severity", fmt.Sprintf("%d", v))
				}
				if raw, ok := a["levels"].([]any); ok {
					for _, item := range raw {
						if lv, ok := item.(string); ok && lv != "" {
							q.Add("level", lv)
						}
					}
				}
				if v := argStr(a, "service"); v != "" {
					q.Set("service", v)
				}
				if v := argStr(a, "integration"); v != "" {
					q.Set("integration", v)
				}
				envArg(q, a)
				limit := argInt(a, "limit", 100)
				if limit <= 0 || limit > 500 {
					limit = 100
				}
				q.Set("limit", fmt.Sprintf("%d", limit))
				if raw, ok := a["attrs"].([]any); ok {
					for _, item := range raw {
						if b, err := json.Marshal(item); err == nil {
							q.Add("attr", string(b))
						}
					}
				}
				return s.get("/api/v1/logs", q)
			}},
		{Name: "sluicio_integration_traffic", Output: integrationTrafficOut, Description: "How one integration's traffic is spread over time: messages and failed messages per bucket of the window. Use it to see when traffic stopped, dipped or spiked, or when failures began; sluicio_get_integration has the totals, sluicio_search_traces the messages themselves.", Schema: objSchema(map[string]any{
			"id":          strProp("The integration id (uuid), from sluicio_list_integrations."),
			"window":      strProp("Time window, e.g. 1h, 24h, 7d. Default 24h."),
			"environment": envProp,
		}, "id"),
			Call: func(a map[string]any) (string, error) {
				id := argStr(a, "id")
				if id == "" {
					return "", fmt.Errorf("id is required")
				}
				q := rangeArg(a, "24h")
				envArg(q, a)
				return s.get("/api/v1/integrations/"+url.PathEscape(id)+"/traffic", q)
			}},
		{Name: "sluicio_metric_series", Output: metricSeriesOut, Description: "Fetch one metric's time series (per service) over a window — the values behind the catalog. Use a metric name from sluicio_metric_catalog.", Schema: objSchema(map[string]any{
			"metric":      strProp("The exact metric name (e.g. servicebus.queue.deadletter_messages)."),
			"service":     strProp("Scope to one service name (optional; omit for all emitting services)."),
			"window":      strProp("Time window, e.g. 1h, 24h. Default 1h."),
			"environment": envProp,
		}, "metric"),
			Call: func(a map[string]any) (string, error) {
				m := argStr(a, "metric")
				if m == "" {
					return "", fmt.Errorf("metric is required")
				}
				q := rangeArg(a, "1h")
				q.Set("metric", m)
				if v := argStr(a, "service"); v != "" {
					q.Add("service", v)
				}
				envArg(q, a)
				return s.get("/api/v1/metric-series", q)
			}},
		{Name: "sluicio_alert_instances", Output: alertInstancesOut, Description: "Recent alert instances (rule firings) — each with its rule, severity, state (firing/resolved), summary, and timestamps. RBAC-filtered. The 'alerts' complement to sluicio_errors: this is rule-firing history, not the open-error feed.", Schema: objSchema(map[string]any{
			"limit":       map[string]any{"type": "integer", "description": "Max instances (1-500). Default 100."},
			"environment": strProp(`Only alerts about this environment, e.g. "production" or "@production" for every environment with that role, with those about no environment in particular. Omit for all.`),
		}),
			Call: func(a map[string]any) (string, error) {
				limit := argInt(a, "limit", 100)
				if limit <= 0 || limit > 500 {
					limit = 100
				}
				q := url.Values{"limit": {fmt.Sprintf("%d", limit)}}
				envArg(q, a)
				return s.get("/api/v1/alert-instances", q)
			}},
		{Name: "sluicio_usage_report", Output: usageReportOut, Description: "The admin usage report (the Usage page): per signal — metrics, logs, traces — how much of what's ingested is NOT watched by any alert rule, with storage estimates (bytes per day / per 30 days) and a per-service breakdown for every signal (services without alert coverage first, each with row count — spans, log records or metric data points — and estimated compressed size). Answers 'what are we storing that nobody alerts on?' and 'what would trimming save?'. To see WHICH metrics are unused, combine with sluicio_metric_catalog and filter rule_count == 0. Requires an admin token — others get a permission error.", Schema: objSchema(map[string]any{
			"window": strProp("Time window the report is computed over, e.g. 24h, 7d, 30d. Default 24h."),
		}),
			Call: func(a map[string]any) (string, error) { return s.get("/api/v1/reports/usage", rangeArg(a, "24h")) }},
		{Name: "sluicio_get_trace", Output: getTraceOut, Description: "Fetch one trace by id — all its spans across services, with timings, errors and the events each span recorded (a recorded exception carries its type, message and stack trace). A span that carries a configured link attribute lists its payload_links, and one that carries a message type its schema. With integration, only that integration's part of the trace is returned, and attribute_labels names its attributes as the integration's Messages view does (iId: Invoice Id). Use a trace_id from sluicio_search_traces or a sample_trace_id from sluicio_errors.", Schema: objSchema(map[string]any{
			"trace_id":    strProp("The trace id (hex string)."),
			"integration": strProp("Read the trace as part of this integration (id, name or slug): its slice of the trace, with its attribute labels."),
		}, "trace_id"),
			Call: s.getTrace},

		{Name: "sluicio_advisor_suggestions", Output: advisorOut, Description: "What this cell collects that nothing consumes, and which alert rules nobody acts on. Returns the Telemetry Advisor's findings (unused metrics, unread log streams, dead-weight span attributes, echoed request headers, possible personal data) and the Alert Fatigue Advisor's (rules that fire unattended, fire continuously, flap, or reach no channel) — each with the counted evidence behind it, what would be LOST by acting, and a ready-to-paste OpenTelemetry Collector config where one applies. Quote the loss statement alongside the saving; a suggestion presented as pure upside is how somebody drops something load-bearing. Filter by advisor (telemetry|alerting). Requires an admin token and an Enterprise licence with the advisor entitlement; others get a permission error. Nothing here changes anything — a human accepts or dismisses each finding in the UI.", Schema: objSchema(map[string]any{
			"advisor": strProp("Limit to one advisor: telemetry or alerting. Omit for both."),
			"state":   strProp("Filter by state: open (default view), accepted, verified or dismissed."),
		}),
			Call: func(a map[string]any) (string, error) {
				q := url.Values{}
				if v := argStr(a, "advisor"); v != "" {
					q.Set("advisor", v)
				}
				if v := argStr(a, "state"); v != "" {
					q.Set("state", v)
				}
				return s.get("/api/v1/advisor/suggestions", q)
			}},

		// The one tool that writes. It does not change monitoring config:
		// it files a proposal a human must approve, which is why it can
		// exist at all in a catalogue that is otherwise read-only.
		{Name: "sluicio_propose_check_tuning", Output: proposeOut, Annotations: proposeAnnotations,
			Description: "Propose a change to an existing alert rule: threshold, severity, for_window, enabled, where it sends (channel_ids) or which environments it watches (environment_mode, environments). This does NOT change anything: it files a reviewable proposal that a human with edit rights approves or rejects, and only approval applies it. Use it when a check is demonstrably too noisy or too quiet and you can say why, citing what you observed (e.g. 'fired 40 times in 24h, every instance auto-resolved within 2 minutes'). Dry-run the new value with sluicio_backtest_rule first and cite how often it would have fired. The rationale is shown verbatim to the reviewer and is required. Get rule ids from sluicio_list_alert_rules, sluicio_health or sluicio_alert_instances; the current values come from the rule itself, so send only the fields you want changed. An empty channel_ids makes the check follow its notification profile; read delivery on sluicio_list_alert_rules to see where it sends today. To change many checks at once, use sluicio_propose_changes: one review instead of one per check.",
			Schema: objSchema(map[string]any{
				"rule_id":   strProp("The alert rule's id (uuid), from sluicio_health or sluicio_alert_instances."),
				"rationale": strProp("Why this change is right, citing what you observed. Shown verbatim to the human reviewer. Required."),
				"threshold": map[string]any{"type": "number", "description": "Proposed new threshold value."},
				"severity":  strProp("Proposed new severity: info, warning or critical."),
				// evaluation_seconds is deliberately absent: the apply path
				// does not persist it, so advertising it would invite an
				// agent to file a proposal a human approves and that then
				// changes nothing. TestProposeSchemaOffersOnlyApplicableFields
				// keeps this list and the API's tunables in step.
				"for_window": strProp("Proposed new sustain window as a Go duration, e.g. \"5m\" — how long the condition must hold before firing."),
				"enabled":    map[string]any{"type": "boolean", "description": "Propose enabling or disabling the rule."},
				"channel_ids": map[string]any{"type": "array", "items": map[string]any{"type": "string"},
					"description": "The channels it should send to (ids from sluicio_list_notification_channels), replacing its own. [] to follow its notification profile instead."},
				"environment_mode": strProp("each (one evaluation per environment) or only (just the listed environments). only needs a check bound to an integration."),
				"environments": map[string]any{"type": "array", "items": map[string]any{"type": "string"},
					"description": "The environments of environment_mode only, e.g. [\"production\"], or [\"@production\"] for every production environment."},
			}, "rule_id", "rationale"),
			Call: func(a map[string]any) (string, error) {
				ruleID := argStr(a, "rule_id")
				if ruleID == "" {
					return "", fmt.Errorf("rule_id is required")
				}
				rationale := argStr(a, "rationale")
				if rationale == "" {
					return "", fmt.Errorf("rationale is required — a proposal without a reason cannot be reviewed")
				}
				// `before` is deliberately omitted: cell-api snapshots the
				// current values itself. An agent-supplied before could be
				// stale or wrong, and it is the input to the drift check
				// that protects a human's concurrent edit.
				changes := make([]map[string]any, 0, len(checkTuningFields))
				for _, f := range checkTuningFields {
					if v, ok := a[f]; ok && v != nil {
						changes = append(changes, map[string]any{"field": f, "after": v})
					}
				}
				if len(changes) == 0 {
					return "", fmt.Errorf("propose at least one of: %s", strings.Join(checkTuningFields, ", "))
				}
				return s.post("/api/v1/proposals", nil, map[string]any{
					"target_kind": "alert_rule",
					"target_id":   ruleID,
					"rationale":   rationale,
					"changes":     changes,
				})
			}},
	}, configTools(s)...)
}
