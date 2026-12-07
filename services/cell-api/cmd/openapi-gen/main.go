// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//
// openapi-gen generates the cell-api OpenAPI document FROM the route table, so
// the spec can't drift from the code. It AST-parses the route-registration
// source for every `mux.HandleFunc("<METHOD> <path>", …)` call, then emits an
// OpenAPI 3.1 paths object (methods, path params, tags, security). Go 1.22's
// ServeMux `{param}` pattern syntax is already OpenAPI's, so paths map 1:1.
//
//	go run ./services/cell-api/cmd/openapi-gen \
//	    -src services/cell-api/internal/api/handlers.go \
//	    -out services/cell-api/internal/api/openapi_gen.json
//	# -check exits non-zero if -out is stale (for CI / make openapi-check).
package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"regexp"
	"sort"
	"strings"
)

func main() {
	src := flag.String("src", "services/cell-api/internal/api/handlers.go", "route-registration source file")
	out := flag.String("out", "services/cell-api/internal/api/openapi_gen.json", "output OpenAPI json path")
	llmsOut := flag.String("llms", "services/cell-api/internal/api/llms_gen.txt", "output llms.txt path")
	check := flag.Bool("check", false, "exit non-zero if outputs are out of date instead of writing")
	flag.Parse()

	routes, err := extractRoutes(*src)
	if err != nil {
		fmt.Fprintln(os.Stderr, "openapi-gen:", err)
		os.Exit(1)
	}
	doc := buildDoc(routes)
	rendered, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		fmt.Fprintln(os.Stderr, "openapi-gen: marshal:", err)
		os.Exit(1)
	}
	rendered = append(rendered, '\n')
	llms := buildLLMs(routes)

	if *check {
		existing, _ := os.ReadFile(*out)
		existingLLMs, _ := os.ReadFile(*llmsOut)
		if !bytes.Equal(existing, rendered) || !bytes.Equal(existingLLMs, llms) {
			fmt.Fprintf(os.Stderr, "openapi-gen: %s / %s is out of date — run `make openapi`\n", *out, *llmsOut)
			os.Exit(1)
		}
		fmt.Printf("openapi-gen: %s + %s are up to date (%d routes)\n", *out, *llmsOut, len(routes))
		return
	}
	if err := os.WriteFile(*out, rendered, 0o644); err != nil {
		fmt.Fprintln(os.Stderr, "openapi-gen: write:", err)
		os.Exit(1)
	}
	if err := os.WriteFile(*llmsOut, llms, 0o644); err != nil {
		fmt.Fprintln(os.Stderr, "openapi-gen: write llms:", err)
		os.Exit(1)
	}
	fmt.Printf("openapi-gen: wrote %s + %s (%d routes)\n", *out, *llmsOut, len(routes))
}

// buildLLMs renders the routes as llms.txt — compact markdown, one line per
// endpoint, grouped by tag. The token-frugal spec for AIs that read docs
// (agents should use MCP instead; the header says so).
func buildLLMs(routes []route) []byte {
	var b strings.Builder
	b.WriteString("# Sluicio API (v1)\n\n")
	b.WriteString("> Self-hosted integration monitoring on OpenTelemetry. Every endpoint returns JSON and is RBAC-filtered to the caller's token.\n\n")
	b.WriteString("Auth: `Authorization: Bearer <token>` — a personal access token or a service-account token (Settings → Service accounts). Time windows: `?range=1h|24h|7d` or `from/to` ISO pair.\n\n")
	b.WriteString("Example: `curl -H \"Authorization: Bearer $TOKEN\" https://<cell>/api/v1/services?range=24h`\n\n")
	b.WriteString("Machine spec: /api/v1/openapi.json · Interactive: /api/docs · AI agents: prefer MCP at POST /api/v1/mcp (same auth, curated read tools).\n")

	byTag := map[string][]route{}
	var tags []string
	for _, r := range routes {
		t := tagFor(r.Path)
		if len(byTag[t]) == 0 {
			tags = append(tags, t)
		}
		byTag[t] = append(byTag[t], r)
	}
	sort.Strings(tags)
	for _, t := range tags {
		b.WriteString("\n## " + t + "\n")
		for _, r := range byTag[t] {
			b.WriteString("- " + r.Method + " " + r.Path + " — " + summaryFor(r.Method, r.Path, t))
			if publicPath(r.Path) {
				b.WriteString(" (no auth)")
			}
			b.WriteString("\n")
		}
	}
	return []byte(b.String())
}

type route struct {
	Method string
	Path   string
}

// extractRoutes parses src and returns every mux.HandleFunc("<METHOD> <path>")
// route in registration order.
func extractRoutes(src string) ([]route, error) {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, src, nil, 0)
	if err != nil {
		return nil, fmt.Errorf("parse %s: %w", src, err)
	}
	var out []route
	ast.Inspect(f, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok || len(call.Args) == 0 {
			return true
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok || sel.Sel.Name != "HandleFunc" {
			return true
		}
		lit, ok := call.Args[0].(*ast.BasicLit)
		if !ok || lit.Kind != token.STRING {
			return true
		}
		pat := strings.Trim(lit.Value, "`\"")
		parts := strings.Fields(pat)
		if len(parts) != 2 { // want "METHOD /path"
			return true
		}
		out = append(out, route{Method: strings.ToUpper(parts[0]), Path: parts[1]})
		return true
	})
	return out, nil
}

var pathParamRe = regexp.MustCompile(`\{([^}]+)\}`)

// publicPath reports whether a path is reachable without authentication.
func publicPath(p string) bool {
	return strings.HasPrefix(p, "/api/v1/auth/") ||
		p == "/healthz" ||
		p == "/api/v1/openapi.json" ||
		p == "/api/v1/llms.txt" ||
		p == "/api/docs" ||
		p == "/api/docs/scalar.js"
}

// tagFor groups a path under a resource tag (the first meaningful segment).
func tagFor(p string) string {
	segs := strings.Split(strings.Trim(p, "/"), "/")
	// drop "api","v1"
	i := 0
	for i < len(segs) && (segs[i] == "api" || segs[i] == "v1") {
		i++
	}
	if i >= len(segs) {
		return "misc"
	}
	if segs[i] == "" {
		return "misc"
	}
	return segs[i]
}

// summaryOverrides carry the handful of routes the noun-and-verb rule
// below gets wrong. It is deliberately tiny: the mechanical summary is
// right for 300-odd CRUD routes, and a table that grew to cover them all
// would just be a second place to keep in step with the code.
//
// The MCP methods are here because llms.txt is READ BY AGENTS, and
// "List mcp" would tell one that GET /api/v1/mcp enumerates something —
// it does not; it exists only to answer 405 with an explanation.
var summaryOverrides = map[string]string{
	"POST /api/v1/mcp":   "MCP Streamable HTTP endpoint — one JSON-RPC message in, one response out",
	"GET /api/v1/mcp":    "Not supported (405) — this endpoint offers no server-initiated event stream",
	"DELETE /api/v1/mcp": "Not supported (405) — the MCP endpoint is stateless and issues no session id",
	// The rule reads the integration id and names the INTEGRATION, so an
	// agent was told these three create, update and delete integrations.
	"POST /api/v1/integrations/{id}/matchers":               "Add one matcher to an integration",
	"PUT /api/v1/integrations/{id}/matchers":                "Replace an integration's whole matcher set (and optionally rule_match) in one transaction",
	"DELETE /api/v1/integrations/{id}/matchers/{matcherId}": "Remove one matcher from an integration",
	// The rule would say "Update integration", which hides that these
	// replace a whole list and that one shape serves all three subjects.
	"PUT /api/v1/integrations/{id}/links": "Replace an integration's external links, the whole list in order",
	"PUT /api/v1/services/{name}/links":   "Replace a service's external links, the whole list in order",
	"PUT /api/v1/systems/{id}/links":      "Replace a system's own external links, the whole list in order",
}

// linksBody is the body of the three external-links routes.
var linksBody = map[string]any{
	"required": true,
	"description": "The complete new list, in the order it is shown; [] removes every link. url must be an absolute http or https address. " +
		"An empty label is shown as the address's host. At most 50 links; labels up to 120 characters, addresses up to 2048. Answers {links} as saved.",
	"content": map[string]any{"application/json": map[string]any{"schema": map[string]any{
		"type": "object", "required": []string{"links"},
		"properties": map[string]any{"links": map[string]any{
			"type": "array", "maxItems": 50,
			"items": map[string]any{
				"type": "object", "required": []string{"url"},
				"properties": map[string]any{
					"label": map[string]any{"type": "string", "maxLength": 120},
					"url":   map[string]any{"type": "string", "format": "uri", "maxLength": 2048},
				},
			},
		}},
	}}},
}

// requestBodies document the body of the few routes whose shape is not
// obvious from the path. Like summaryOverrides it is kept small: the
// mechanical document is honest about knowing only the route table.
var requestBodies = map[string]map[string]any{
	"PUT /api/v1/integrations/{id}/links": linksBody,
	"PUT /api/v1/services/{name}/links":   linksBody,
	"PUT /api/v1/systems/{id}/links":      linksBody,
}

func summaryFor(method, p, tag string) string {
	if s, ok := summaryOverrides[method+" "+p]; ok {
		return s
	}
	last := p[strings.LastIndex(p, "/")+1:]
	byID := strings.HasPrefix(last, "{")
	noun := strings.TrimSuffix(tag, "s")
	switch method {
	case "GET":
		if byID {
			return "Get " + noun
		}
		return "List " + tag
	case "POST":
		return "Create " + noun
	case "PUT", "PATCH":
		return "Update " + noun
	case "DELETE":
		return "Delete " + noun
	}
	return method + " " + p
}

func buildDoc(routes []route) map[string]any {
	paths := map[string]map[string]any{}
	tagSet := map[string]bool{}

	for _, r := range routes {
		tag := tagFor(r.Path)
		tagSet[tag] = true

		op := map[string]any{
			"summary":     summaryFor(r.Method, r.Path, tag),
			"operationId": operationID(r.Method, r.Path),
			"tags":        []string{tag},
			"responses": map[string]any{
				"200": map[string]any{"description": "OK"},
			},
		}
		if publicPath(r.Path) {
			op["security"] = []any{} // explicitly no auth
		} else {
			(op["responses"].(map[string]any))["401"] = map[string]any{"description": "Unauthenticated"}
		}
		if params := pathParams(r.Path); len(params) > 0 {
			op["parameters"] = params
		}
		if body, ok := requestBodies[r.Method+" "+r.Path]; ok {
			op["requestBody"] = body
		}

		if paths[r.Path] == nil {
			paths[r.Path] = map[string]any{}
		}
		paths[r.Path][strings.ToLower(r.Method)] = op
	}

	tags := make([]map[string]any, 0, len(tagSet))
	names := make([]string, 0, len(tagSet))
	for t := range tagSet {
		names = append(names, t)
	}
	sort.Strings(names)
	for _, t := range names {
		tags = append(tags, map[string]any{"name": t})
	}

	return map[string]any{
		"openapi": "3.1.0",
		"info": map[string]any{
			"title":       "Sluicio API",
			"version":     "v1",
			"description": "Sluicio cell-api. Authenticate with a session cookie (browser) or a Bearer token — a personal access token or a service-account token (see Settings → Service accounts). Generated from the route table; do not edit by hand.",
		},
		"servers": []any{map[string]any{"url": "/"}},
		"security": []any{
			map[string]any{"bearerAuth": []any{}},
			map[string]any{"cookieAuth": []any{}},
		},
		"components": map[string]any{
			"securitySchemes": map[string]any{
				"bearerAuth": map[string]any{
					"type": "http", "scheme": "bearer",
					"description": "Personal access token (con_pat_…) or service-account token (con_sa_…).",
				},
				"cookieAuth": map[string]any{
					"type": "apiKey", "in": "cookie", "name": "Sluicio-Session",
				},
			},
		},
		"tags":  tags,
		"paths": paths,
	}
}

func pathParams(p string) []any {
	var out []any
	for _, m := range pathParamRe.FindAllStringSubmatch(p, -1) {
		out = append(out, map[string]any{
			"name": m[1], "in": "path", "required": true,
			"schema": map[string]any{"type": "string"},
		})
	}
	return out
}

var nonAlnum = regexp.MustCompile(`[^a-zA-Z0-9]+`)

func operationID(method, p string) string {
	clean := nonAlnum.ReplaceAllString(strings.Trim(p, "/"), "_")
	return strings.ToLower(method) + "_" + clean
}
