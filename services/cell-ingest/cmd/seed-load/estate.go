// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//
// The load estate: an integration landscape shaped like a real cell's,
// built deterministically from a seed so every run of a load test reads
// the same telemetry. Four kinds of integration, in the proportions a
// customer cell shows:
//
//	chain        dedicated services, one member each        (60%)
//	shared       through the shared ESB, told apart by the
//	             integration.flow attribute on the ESB spans (20%)
//	descendants  through the shared B2B hub, selected by the
//	             service and http.route on the hub span with
//	             include descendants, so the translator spans
//	             below it come along although they carry no
//	             route (10%)
//	prefix       a batch job whose services share a prefix  (10%)
//
// A slice of platform traffic belongs to no integration, as on any cell.
// Volume across integrations is skewed (Zipf), so a few flows carry most
// of the traffic and many are quiet.

package main

import (
	"fmt"
	"math"
	"math/rand/v2"
	"strings"
)

type flowKind int

const (
	kindChain flowKind = iota
	kindShared
	kindDescendants
	kindPrefix
	kindPlatform // not an integration: traffic nobody configured
)

func (k flowKind) String() string {
	return [...]string{"chain", "shared", "descendants", "prefix", "platform"}[k]
}

// Shared services carry several integrations' traffic.
const (
	esbGateway    = "esb-gateway"
	esbRouter     = "esb-router"
	b2bHub        = "b2b-hub"
	b2bTranslator = "b2b-translator"
)

var domains = []string{
	"orders", "invoices", "payments", "shipments", "customers", "products",
	"prices", "inventory", "claims", "policies", "payroll", "employees",
	"ledger", "edi", "bank", "tax", "assets", "contracts", "returns", "suppliers",
}

var chainRoles = []string{"intake", "validator", "transformer", "router", "adapter", "archiver"}

// hop is one service's part of a flow, in call order.
type hop struct {
	Service string
	// Entry is the span the hop starts with: SERVER for the first hop of a
	// request flow, CONSUMER for a hop fed by a queue.
	EntryName string
	EntryKind string
	// Steps are INTERNAL children of the entry span.
	Steps []string
	// Messaging names the queue between this hop and the next; "" is a
	// synchronous HTTP call.
	Messaging string
}

// flow is one integration (or the platform traffic) as telemetry.
type flow struct {
	Index        int
	Slug         string
	Name         string
	Domain       string
	Kind         flowKind
	Hops         []hop
	Weight       float64 // share of all traces, sums to 1 over the estate
	ErrorRate    float64 // chance a trace fails at some hop
	DelayRate    float64 // chance one hand-off waits minutes in a queue
	LostRate     float64 // chance a message stops between two hops, no error
	RuleMatchAll bool
	// FlowKey is the value that tells this flow apart on a shared
	// service: integration.flow on the ESB, http.route on the hub.
	FlowKey string
}

// estate is the whole landscape.
type estate struct {
	Flows []flow
}

// integrations are the flows a cell configures.
func (e estate) integrations() []flow {
	out := make([]flow, 0, len(e.Flows))
	for _, f := range e.Flows {
		if f.Kind != kindPlatform {
			out = append(out, f)
		}
	}
	return out
}

// services lists every service once, in a stable order.
func (e estate) services() []string {
	seen := map[string]bool{}
	var out []string
	for _, f := range e.Flows {
		for _, h := range f.Hops {
			if !seen[h.Service] {
				seen[h.Service] = true
				out = append(out, h.Service)
			}
		}
	}
	return out
}

// platformShare is the part of all traces that belongs to no integration.
const platformShare = 0.05

// buildEstate makes n integrations plus the platform traffic. The same
// (n, seed) always gives the same estate.
func buildEstate(n int, seed uint64) estate {
	rng := rand.New(rand.NewPCG(seed, 0x5eed))
	flows := make([]flow, 0, n+1)
	for i := 0; i < n; i++ {
		flows = append(flows, buildFlow(i, rng))
	}

	// Zipf weights over a shuffled rank, so heavy and quiet flows are
	// spread over the kinds rather than all heavy flows being chains.
	ranks := rng.Perm(n)
	var total float64
	for i := range flows {
		flows[i].Weight = 1 / math.Pow(float64(ranks[i]+1), 0.8)
		total += flows[i].Weight
	}
	for i := range flows {
		flows[i].Weight = flows[i].Weight / total * (1 - platformShare)
	}

	flows = append(flows, flow{
		Index: n, Slug: "platform", Name: "Platform", Domain: "platform", Kind: kindPlatform,
		Hops: []hop{
			{Service: "platform-api-gateway", EntryName: "GET /api/{resource}", EntryKind: "SERVER", Steps: []string{"authorize"}},
			{Service: "platform-auth", EntryName: "POST /token", EntryKind: "SERVER", Steps: []string{"verify_credentials"}},
		},
		Weight: platformShare, ErrorRate: 0.002,
	})
	return estate{Flows: flows}
}

func buildFlow(i int, rng *rand.Rand) flow {
	domain := domains[i%len(domains)]
	f := flow{
		Index:  i,
		Domain: domain,
		// A real cell's error rates are mostly low with a few noisy flows.
		ErrorRate: 0.003 + rng.Float64()*0.02,
		DelayRate: 0.02,
		LostRate:  0.004,
	}
	if rng.IntN(8) == 0 {
		f.ErrorRate = 0.06 + rng.Float64()*0.08
	}
	queue := func(to string) string { return fmt.Sprintf("%s.%s.%02d", domain, to, i) }

	switch i % 10 {
	case 6, 7:
		f.Kind = kindShared
		f.Slug = fmt.Sprintf("%s-esb-%02d", domain, i)
		f.Name = fmt.Sprintf("%s via ESB %02d", title(domain), i)
		f.FlowKey = f.Slug
		f.Hops = []hop{
			{Service: fmt.Sprintf("%s-source-%02d", domain, i), EntryName: "POST /" + domain, EntryKind: "SERVER", Steps: []string{"validate"}, Messaging: queue("esb")},
			{Service: esbGateway, EntryName: "receive " + domain, EntryKind: "CONSUMER", Steps: []string{"map_envelope"}},
			{Service: esbRouter, EntryName: "route", EntryKind: "INTERNAL", Steps: []string{"resolve_endpoint"}, Messaging: queue("out")},
			{Service: fmt.Sprintf("%s-target-%02d", domain, i), EntryName: "consume " + domain, EntryKind: "CONSUMER", Steps: []string{"transform", "write"}},
		}
	case 8:
		f.Kind = kindDescendants
		f.Slug = fmt.Sprintf("%s-b2b-%02d", domain, i)
		f.Name = fmt.Sprintf("%s B2B partner %02d", title(domain), i)
		f.FlowKey = fmt.Sprintf("/b2b/v1/partners/{partnerId}/%s/%02d", domain, i)
		f.Hops = []hop{
			{Service: b2bHub, EntryName: "receive_document", EntryKind: "SERVER", Steps: []string{"authenticate_partner"}},
			{Service: b2bTranslator, EntryName: "translate", EntryKind: "INTERNAL", Steps: []string{"parse_edifact", "map_to_canonical"}, Messaging: queue("b2b")},
			{Service: fmt.Sprintf("%s-b2b-adapter-%02d", domain, i), EntryName: "consume " + domain, EntryKind: "CONSUMER", Steps: []string{"write"}},
		}
	case 9:
		f.Kind = kindPrefix
		f.Slug = fmt.Sprintf("%s-batch-%02d", domain, i)
		f.Name = fmt.Sprintf("%s nightly batch %02d", title(domain), i)
		pre := fmt.Sprintf("%s-batch-%02d-", domain, i)
		f.Hops = []hop{
			{Service: pre + "extract", EntryName: "run_job", EntryKind: "INTERNAL", Steps: []string{"query_source"}, Messaging: queue("stage")},
			{Service: pre + "transform", EntryName: "consume stage", EntryKind: "CONSUMER", Steps: []string{"transform_rows"}},
			{Service: pre + "load", EntryName: "load", EntryKind: "INTERNAL", Steps: []string{"bulk_insert"}},
		}
	default:
		f.Kind = kindChain
		f.Slug = fmt.Sprintf("%s-flow-%02d", domain, i)
		f.Name = fmt.Sprintf("%s flow %02d", title(domain), i)
		f.RuleMatchAll = i%15 == 4
		n := 2 + rng.IntN(4) // 2 to 5 services
		for h := 0; h < n; h++ {
			role := chainRoles[h%len(chainRoles)]
			hp := hop{
				Service:   fmt.Sprintf("%s-%s-%02d", domain, role, i),
				EntryName: "consume " + domain,
				EntryKind: "CONSUMER",
				Steps:     []string{role},
			}
			if h == 0 {
				hp.EntryName, hp.EntryKind = "POST /"+domain, "SERVER"
			}
			if h < n-1 && rng.IntN(3) > 0 {
				hp.Messaging = queue(chainRoles[(h+1)%len(chainRoles)])
			}
			if rng.IntN(2) == 0 {
				hp.Steps = append(hp.Steps, "persist")
			}
			f.Hops = append(f.Hops, hp)
		}
	}
	return f
}

func title(s string) string { return strings.ToUpper(s[:1]) + s[1:] }

// pick returns the index of the flow a new trace belongs to.
func (e estate) pick(rng *rand.Rand) int {
	x := rng.Float64()
	for i, f := range e.Flows {
		x -= f.Weight
		if x < 0 {
			return i
		}
	}
	return len(e.Flows) - 1
}

// avgSpansPerTrace is what a trace of the estate weighs on average, from
// the shapes (error and lost traces stop early, so it is a slight
// overestimate). Used to turn a span target into a trace count.
func (e estate) avgSpansPerTrace() float64 {
	var s float64
	for _, f := range e.Flows {
		n := 0
		for i, h := range f.Hops {
			n += 1 + len(h.Steps)
			if i < len(f.Hops)-1 {
				n++ // the hand-off to the next hop
			} else {
				n++ // the last hop's call out
			}
		}
		s += f.Weight * float64(n)
	}
	return s
}
