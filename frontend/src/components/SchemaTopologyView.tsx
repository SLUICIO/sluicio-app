// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//
// The Schemas view of the topology (issue #53): how messages move from
// schema to schema across services, also where the trace stops. An assumed
// dependency is dashed, says why it is there, and is confirmed or dismissed
// by a person. The panel beside the graph is about the selected schema or
// service, or lists what is waiting for an answer.

import { useEffect, useMemo, useState, type ReactNode } from "react";
import { Link, useSearchParams } from "react-router-dom";
import { api } from "../api/client";
import type { SchemaDependency, SchemaTopology, TopologySchema } from "../api/types";
import { environmentLabel } from "../lib/activeEnvironment";
import { formatNumber, formatRelative } from "../lib/format";
import { buildSchemaGraph, schemaNodeId, type SchemaEdgeState } from "../lib/schemaTopology";
import { canSeeSettingsTab } from "../lib/settingsAccess";
import { useCurrentUser } from "../lib/useCurrentUser";
import SchemaFlow, { EDGE_COLOR, EDGE_DASH } from "./SchemaFlow";
import SchemaLink from "./SchemaLink";
import SearchableSelect from "./SearchableSelect";
import ServiceInspector from "./ServiceInspector";

const PERIODS = [
  { value: "24h", label: "Last 24 hours" },
  { value: "7d", label: "Last 7 days" },
  { value: "30d", label: "Last 30 days" },
];

type Decision = "confirmed" | "dismissed" | "";

export default function SchemaTopologyView() {
  const { can, isOperator, managed } = useCurrentUser();
  const canWrite = can("integration.write");
  const canConfigure = can("org.manage") && canSeeSettingsTab("system", { isOperator, managed, isAdmin: can("org.manage") });

  // What is selected is in the address, so the catalogue can link here and
  // Back from a service's page returns to it. A schema or a service, not both.
  const [params, setParams] = useSearchParams();
  const selected = params.get("schema") ?? "";
  const service = params.get("service");
  const select = (id: string, kind: "schema" | "service" = "schema") =>
    setParams(
      (cur) => {
        const next = new URLSearchParams(cur);
        next.delete("schema");
        next.delete("service");
        if (id) next.set(kind, id);
        return next;
      },
      { replace: true },
    );

  const [period, setPeriod] = useState("7d");
  const [showAssumed, setShowAssumed] = useState(true);
  const [topo, setTopo] = useState<SchemaTopology | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);
  const [reads, setReads] = useState(0);

  useEffect(() => {
    let live = true;
    api
      .getSchemaTopology(period)
      .then((t) => {
        if (!live) return;
        setTopo(t);
        setError(null);
      })
      .catch((e) => live && setError(String((e as Error).message ?? e)));
    return () => {
      live = false;
    };
  }, [period, reads]);

  const graph = useMemo(() => (topo ? buildSchemaGraph(topo, showAssumed) : null), [topo, showAssumed]);
  const selectedNodes = useMemo(
    () =>
      (graph?.nodes ?? [])
        .filter((n) => (n.kind === "service" ? n.label === service : n.id === schemaNodeId(selected)))
        .map((n) => n.id),
    [graph, selected, service],
  );
  const byId = useMemo(() => new Map((topo?.schemas ?? []).map((s) => [s.id, s])), [topo]);
  const name = (id: string) => byId.get(id)?.name ?? "a schema";

  const decide = async (d: SchemaDependency, decision: Decision) => {
    setBusy(true);
    setError(null);
    try {
      await api.putSchemaDependency({ schema_id: d.schema_id, source: d.source, target: d.target, decision });
      setReads((n) => n + 1);
    } catch (e) {
      setError(String((e as Error).message ?? e));
    } finally {
      setBusy(false);
    }
  };

  if (!topo || !graph) {
    return error ? <div className="alert alert--error" role="alert">{error}</div> : <div className="muted">Loading…</div>;
  }
  if (!topo.enabled) {
    return (
      <div className="muted" style={{ padding: 24, lineHeight: 1.55 }} data-testid="schema-topology-off">
        Nothing says what the messages are called. Once the span attribute that names the message type is chosen, this view
        shows how schemas lead to each other.{" "}
        {canConfigure ? (
          <Link to="/settings?tab=system&sub=schemas">Choose it in the settings</Link>
        ) : (
          "An administrator chooses it in the system settings."
        )}
      </div>
    );
  }

  const schema = byId.get(selected);
  const deps = topo.dependencies.filter((d) => !schema || d.schema_id === schema.id);
  const dismissed = topo.dismissed.filter((d) => !schema || d.schema_id === schema.id);
  const card = (d: SchemaDependency) => (
    <DependencyCard key={`${d.schema_id}|${d.source}|${d.target}`} d={d} canWrite={canWrite} busy={busy} onDecide={decide} />
  );

  return (
    <div style={{ display: "flex", flexDirection: "column", flex: 1, minHeight: 0 }} data-testid="schema-topology">
      <div style={{ display: "flex", alignItems: "center", gap: 10, marginBottom: 10, flexWrap: "wrap" }}>
        <SearchableSelect
          value={selected}
          onChange={select}
          options={topo.schemas.map((s) => s.id)}
          labelFor={name}
          allLabel="All schemas"
          placeholder="Find a schema…"
        />
        <select className="toolbar__select" value={period} onChange={(e) => setPeriod(e.target.value)} aria-label="Period">
          {PERIODS.map((p) => (
            <option key={p.value} value={p.value}>
              {p.label}
            </option>
          ))}
        </select>
        <label
          style={{ display: "inline-flex", alignItems: "center", gap: 6, fontSize: 13 }}
          title="The services stay either way: that they receive the schema is known. Only which service sent it to them is assumed."
        >
          <input type="checkbox" checked={showAssumed} onChange={(e) => setShowAssumed(e.target.checked)} />
          Show assumed senders
        </label>
        <span style={{ flex: 1 }} />
        <Legend state="observed">Seen in traces</Legend>
        <Legend state="assumed">Assumed</Legend>
        <Legend state="confirmed">Confirmed</Legend>
        <Legend state="unknown">Sender or cause unknown</Legend>
      </div>
      {error && <div className="alert alert--error" role="alert" style={{ marginBottom: 8 }}>{error}</div>}

      <div style={{ display: "flex", gap: 12, flex: 1, minHeight: 480 }}>
        <div style={{ flex: 1, minWidth: 0, border: "1px solid var(--border)", borderRadius: 8, overflow: "hidden" }}>
          {graph.nodes.length === 0 ? (
            <div className="muted" style={{ padding: 24 }}>
              No service sent or received a schema in this period.
            </div>
          ) : (
            <SchemaFlow
              graph={graph}
              selected={selectedNodes}
              onSelect={(n) =>
                n?.kind === "service" ? select(n.label, "service") : select(n?.schemaId ?? "")
              }
            />
          )}
        </div>

        {service ? (
          <aside style={{ width: 340, flexShrink: 0 }} aria-label={service}>
            <ServiceInspector serviceName={service} window={period} />
          </aside>
        ) : (
          <aside
            className="rounded-lg border bg-surface-2"
            style={{ width: 340, flexShrink: 0, borderColor: "var(--border)", overflow: "auto" }}
            aria-label={schema ? schema.name : "Dependencies"}
          >
            <div className="border-b border-border px-4 py-3">
              <h2 style={{ fontSize: 15, fontWeight: 600, margin: 0, overflowWrap: "anywhere" }}>
                {schema ? <SchemaLink schema={{ id: schema.id, name: schema.name }} /> : "Where the trace stops"}
              </h2>
              <div className="muted" style={{ fontSize: 12.5, marginTop: 2, lineHeight: 1.5 }}>
                {schema
                  ? "Where it comes from, where it goes and who handles it."
                  : "Services that send and receive the same schema with no trace between them. An assumption changes nothing else until somebody confirms it."}
              </div>
            </div>
            <div className="px-4 py-3" style={{ display: "flex", flexDirection: "column", gap: 16 }}>
              {schema && <SchemaDetail topo={topo} schema={schema} name={name} onSelect={select} />}
              {schema ? (
                deps.length > 0 && <Section title="Depends on each other">{deps.map(card)}</Section>
              ) : (
                <>
                  <Section title="Assumed" empty="Nothing is assumed.">
                    {deps.filter((d) => d.state === "assumed").map(card)}
                  </Section>
                  {deps.some((d) => d.state === "confirmed") && (
                    <Section title="Confirmed">{deps.filter((d) => d.state === "confirmed").map(card)}</Section>
                  )}
                </>
              )}
              {dismissed.length > 0 && <Section title="Dismissed">{dismissed.map(card)}</Section>}
            </div>
          </aside>
        )}
      </div>
    </div>
  );
}

function Legend({ state, children }: { state: SchemaEdgeState; children: ReactNode }) {
  return (
    <span className="muted" style={{ display: "inline-flex", alignItems: "center", gap: 6, fontSize: 12 }}>
      <svg width="26" height="6" aria-hidden>
        <line x1="0" y1="3" x2="26" y2="3" stroke={EDGE_COLOR[state]} strokeWidth="2" strokeDasharray={EDGE_DASH[state]} />
      </svg>
      {children}
    </span>
  );
}

function Section({ title, empty, children }: { title: string; empty?: string; children: ReactNode[] }) {
  return (
    <section>
      <h3 style={{ fontSize: 12.5, fontWeight: 600, margin: "0 0 6px" }}>{title}</h3>
      {children.length > 0 ? (
        <div style={{ display: "flex", flexDirection: "column", gap: 8 }}>{children}</div>
      ) : (
        <div className="muted" style={{ fontSize: 13 }}>{empty}</div>
      )}
    </section>
  );
}

const serviceLink = (s: string) => (
  <Link to={`/services/${encodeURIComponent(s)}`} style={{ overflowWrap: "anywhere" }}>
    {s}
  </Link>
);

function SchemaDetail({ topo, schema, name, onSelect }: { topo: SchemaTopology; schema: TopologySchema; name: (id: string) => string; onSelect: (id: string) => void }) {
  const into = topo.steps.filter((s) => s.to_schema_id === schema.id);
  const onward = topo.steps.filter((s) => s.from_schema_id === schema.id);
  const integrations = topo.integrations[schema.id] ?? [];
  const other = (id: string) => (
    <button type="button" className="btn btn--link" style={{ padding: 0, fontSize: 13, overflowWrap: "anywhere", textAlign: "left" }} onClick={() => onSelect(id)}>
      {name(id)}
    </button>
  );
  const row = { fontSize: 13, lineHeight: 1.5 };
  return (
    <>
      <Section title="Comes from" empty="No service was seen sending it.">
        {[
          ...into.map((s) => (
            <div key={`${s.service}|${s.from_schema_id}`} style={row}>
              {other(s.from_schema_id)} through {serviceLink(s.service)}{" "}
              <span className="muted">{formatNumber(s.count)}×</span>
            </div>
          )),
          ...schema.senders
            .filter((x) => !into.some((s) => s.service === x))
            .map((x) => (
              <div key={x} style={row}>
                {serviceLink(x)} <span className="muted">sends it</span>
              </div>
            )),
        ]}
      </Section>
      <Section title="Goes to" empty="No service was seen receiving it.">
        {[
          ...onward.map((s) => (
            <div key={`${s.service}|${s.to_schema_id}`} style={row}>
              {other(s.to_schema_id)} through {serviceLink(s.service)}{" "}
              <span className="muted">{formatNumber(s.count)}×</span>
            </div>
          )),
          ...schema.receivers
            .filter((x) => !onward.some((s) => s.service === x))
            .map((x) => (
              <div key={x} style={row}>
                {serviceLink(x)} <span className="muted">receives it</span>
              </div>
            )),
        ]}
      </Section>
      {(schema.handlers?.length ?? 0) > 0 && (
        <Section title="Also handled by">{schema.handlers!.map((x) => <div key={x} style={row}>{serviceLink(x)}</div>)}</Section>
      )}
      {integrations.length > 0 && (
        <Section title="Integrations">
          {integrations.map((i) => (
            <div key={i.id} style={row}>
              <Link to={`/integrations/${i.id}`}>{i.name}</Link>
            </div>
          ))}
        </Section>
      )}
      {schema.unresolved && (
        <p className="muted" style={{ fontSize: 13, margin: 0, lineHeight: 1.5 }}>
          Several services send it and several receive it, and nothing tells which of them belong together. A queue name or a
          message id on the spans would.
        </p>
      )}
    </>
  );
}

const STATE: Record<SchemaDependency["state"], { label: string; badge: string }> = {
  observed: { label: "Seen in traces", badge: "badge" },
  assumed: { label: "Assumed", badge: "badge sev-warn" },
  confirmed: { label: "Confirmed", badge: "badge" },
  dismissed: { label: "Dismissed", badge: "badge" },
};

function DependencyCard({ d, canWrite, busy, onDecide }: { d: SchemaDependency; canWrite: boolean; busy: boolean; onDecide: (d: SchemaDependency, decision: Decision) => void }) {
  const envs = (d.environments ?? []).map(environmentLabel);
  const button = (decision: Decision, label: string, primary = false) => (
    <button
      type="button"
      className={`btn btn--sm${primary ? " btn--primary" : ""}`}
      disabled={busy}
      onClick={() => onDecide(d, decision)}
      aria-label={`${label}: ${d.source} to ${d.target}`}
    >
      {label}
    </button>
  );
  return (
    <div style={{ border: "1px solid var(--border)", borderRadius: 8, padding: "10px 12px" }} data-testid="schema-dependency">
      <div style={{ display: "flex", gap: 8, alignItems: "flex-start", justifyContent: "space-between" }}>
        <div style={{ fontSize: 13, fontWeight: 600, lineHeight: 1.5 }}>
          {serviceLink(d.source)} → {serviceLink(d.target)}
        </div>
        <span className={STATE[d.state].badge} style={{ flexShrink: 0 }}>
          {STATE[d.state].label}
        </span>
      </div>
      <p style={{ fontSize: 12.5, margin: "6px 0 0", lineHeight: 1.5, overflowWrap: "anywhere" }}>{d.reason}</p>
      <div className="muted" style={{ fontSize: 12, marginTop: 4 }}>
        {[
          envs.length > 0 ? envs.join(", ") : "",
          d.decided_by && d.decided_at ? `${STATE[d.state].label.toLowerCase()} by ${d.decided_by} ${formatRelative(d.decided_at)}` : "",
        ]
          .filter(Boolean)
          .join(" · ")}
      </div>
      {canWrite && d.state !== "observed" && (
        <div style={{ display: "flex", gap: 8, marginTop: 8 }}>
          {d.state === "assumed" ? (
            <>
              {button("confirmed", "Confirm", true)}
              {button("dismissed", "Dismiss")}
            </>
          ) : (
            button("", d.state === "confirmed" ? "Take back" : "Bring back")
          )}
        </div>
      )}
    </div>
  );
}
