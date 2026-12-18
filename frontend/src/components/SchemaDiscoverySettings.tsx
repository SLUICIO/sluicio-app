// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//
// System settings → Schemas: which span attributes name a message type
// (issue #52). Every value becomes a schema, with the services that send
// and receive it. The server validates and reads the spans; this page
// edits the setting and shows what it would find.

import { useEffect, useMemo, useState } from "react";
import { Link } from "react-router-dom";
import { api } from "../api/client";
import type { SchemaDiscovery, SchemaDiscoveryAttribute, SchemaDiscoveryPreview, SchemaSpanKind } from "../api/types";
import { DIRECTION_VERB, aliasProblem, aliasRows, discoveryWire, windowChoices, windowLabel, type AliasRow } from "../lib/schemaLinks";
import { formatRelative } from "../lib/format";
import SearchableSelect from "./SearchableSelect";

const MAX = 10;
// Set by the CloudEvents SDKs and never anything but a message type.
const SUGGESTED = "cloudevents.event_type";

const KINDS: { value: SchemaSpanKind; label: string }[] = [
  { value: "consumer", label: "Received from a queue" },
  { value: "producer", label: "Sent to a queue" },
  { value: "server", label: "Incoming calls" },
  { value: "client", label: "Outgoing calls" },
  { value: "internal", label: "Other spans" },
];

const message = (e: unknown) => String((e as Error).message ?? e);

export default function SchemaDiscoverySettings() {
  const [loaded, setLoaded] = useState<SchemaDiscovery | null>(null);
  const [attributes, setAttributes] = useState<SchemaDiscoveryAttribute[]>([]);
  const [aliases, setAliases] = useState<AliasRow[]>([]);
  const [within, setWithin] = useState(24);
  const [keys, setKeys] = useState<string[]>([]);
  const [services, setServices] = useState<string[]>([]);
  const [names, setNames] = useState<string[]>([]);
  const [preview, setPreview] = useState<SchemaDiscoveryPreview | null>(null);
  const [busy, setBusy] = useState<"" | "save" | "preview" | "restore">("");
  const [error, setError] = useState<string | null>(null);
  const [saved, setSaved] = useState<string | null>(null);

  // current says whether the answer is still wanted: one that comes late
  // must not replace what somebody has begun to edit.
  const load = (current = () => true) =>
    api
      .getSchemaDiscovery()
      .then((r) => {
        if (!current()) return;
        setLoaded(r);
        setAttributes(r.attributes ?? []);
        setAliases(aliasRows(r.aliases ?? {}));
        setWithin(r.assume_within_hours ?? 24);
      })
      .catch((e) => current() && setError(message(e)));

  useEffect(() => {
    let live = true;
    void load(() => live);
    // Suggestions for the pickers; each works without them.
    api
      .messageFields("7d")
      .then((r) => {
        const seen = new Set<string>();
        for (const f of r.fields ?? []) for (const k of f.attributeKeys ?? []) if (k.source === "span") seen.add(k.key);
        setKeys([...seen].sort());
      })
      .catch(() => setKeys([]));
    api
      .listServices("7d", false, { env: [] })
      .then((r) => setServices([...new Set((r.services ?? []).map((s) => s.service_name))].sort()))
      .catch(() => setServices([]));
    api
      .listSchemaNames()
      .then((r) => setNames([...new Set((r.schemas ?? []).map((s) => s.name))]))
      .catch(() => setNames([]));
    return () => {
      live = false;
    };
  }, []);

  const wire = useMemo(() => discoveryWire(attributes, aliases, within), [attributes, aliases, within]);
  if (!loaded) return error ? <div className="alert alert--error">{error}</div> : null;

  const dirty =
    JSON.stringify(wire) !== JSON.stringify(discoveryWire(loaded.attributes ?? [], aliasRows(loaded.aliases ?? {}), loaded.assume_within_hours ?? 24));
  const problems = attributes.map((a, i) => {
    if (!a.key.trim()) return "Pick the attribute.";
    if (attributes.findIndex((x) => x.key.trim() === a.key.trim()) !== i) return "Listed twice.";
    if (a.kinds.length === 0) return "Pick at least one kind of span.";
    return null;
  });
  const aliasProblems = aliases.map((_, i) => aliasProblem(aliases, i));
  const invalid = problems.some(Boolean) || aliasProblems.some(Boolean);
  const removedKeys = (loaded.attributes ?? []).filter((a) => !attributes.some((x) => x.key.trim() === a.key));

  const touched = () => {
    setSaved(null);
    setPreview(null);
  };
  const update = (i: number, patch: Partial<SchemaDiscoveryAttribute>) => {
    setAttributes((cur) => cur.map((a, j) => (j === i ? { ...a, ...patch } : a)));
    touched();
  };
  const updateAlias = (i: number, patch: Partial<AliasRow>) => {
    setAliases((cur) => cur.map((a, j) => (j === i ? { ...a, ...patch } : a)));
    touched();
  };

  const run = async (what: "save" | "preview" | "restore", fn: () => Promise<void>) => {
    setBusy(what);
    setError(null);
    try {
      await fn();
    } catch (e) {
      setError(message(e));
    } finally {
      setBusy("");
    }
  };
  const save = () =>
    run("save", async () => {
      const r = await api.putSchemaDiscovery(wire);
      await load();
      const removed = r.removed?.length ?? 0;
      setSaved(
        [
          "Saved.",
          removed > 0 ? `${removed} schema${removed === 1 ? "" : "s"} no longer found ${removed === 1 ? "was" : "were"} removed.` : "",
          wire.attributes.length > 0 ? "The last seven days are being read now." : "",
        ]
          .filter(Boolean)
          .join(" "),
      );
    });

  return (
    <div style={{ maxWidth: 720 }} data-testid="schema-discovery-settings">
      <p className="muted" style={{ fontSize: 13, marginBottom: 18, lineHeight: 1.55 }}>
        Span attributes that name the type of a message, such as <code>order.created</code>. Every value becomes a schema
        in the <Link to="/schemas">catalogue</Link>, with the services that send and receive it. Telemetry says what a
        message is called, not what it looks like, so a discovered schema has no body until somebody adds one. When a
        span carries several of the attributes, the one listed first counts.
      </p>

      <div style={{ display: "flex", flexDirection: "column", gap: 12 }}>
        {attributes.length === 0 && (
          <span className="muted" style={{ fontSize: 13 }}>
            No attributes. Schemas are only made by hand.
          </span>
        )}
        {attributes.map((a, i) => {
          const stopped = loaded.stopped?.[a.key];
          return (
            <div
              key={i}
              className="rounded-lg border bg-surface-2"
              style={{ borderColor: "var(--border)", padding: 12 }}
              data-testid="schema-attribute-row"
            >
              <div style={{ display: "flex", gap: 10, alignItems: "flex-end", flexWrap: "wrap" }}>
                <label className="form__label" style={{ display: "flex", flexDirection: "column", gap: 4 }}>
                  Attribute
                  <SearchableSelect
                    variant="field"
                    value={a.key}
                    onChange={(v) => update(i, { key: v })}
                    options={keys.includes(SUGGESTED) ? keys : [SUGGESTED, ...keys]}
                    withoutAll
                    creatable
                    allLabel="Pick an attribute…"
                    placeholder="Type an attribute key…"
                    createLabel={(typed) => `Use “${typed}”`}
                  />
                </label>
                <button
                  type="button"
                  className="btn"
                  style={{ marginLeft: "auto" }}
                  onClick={() => {
                    setAttributes((cur) => cur.filter((_, j) => j !== i));
                    touched();
                  }}
                  aria-label={`Remove ${a.key || "this attribute"}`}
                >
                  Remove
                </button>
              </div>

              <div className="form__label" style={{ marginTop: 12 }}>
                <span>Read on</span>
                <span style={{ display: "flex", flexWrap: "wrap", gap: "6px 16px", marginTop: 4 }}>
                  {KINDS.map((k) => (
                    <label key={k.value} style={{ display: "inline-flex", alignItems: "center", gap: 6, fontSize: 13.5, fontWeight: 400 }}>
                      <input
                        type="checkbox"
                        checked={a.kinds.includes(k.value)}
                        onChange={(e) =>
                          update(i, {
                            kinds: KINDS.map((x) => x.value).filter((x) => (x === k.value ? e.target.checked : a.kinds.includes(x))),
                          })
                        }
                      />
                      {k.label}
                    </label>
                  ))}
                </span>
              </div>

              <div className="form__label" style={{ marginTop: 12 }}>
                <span>Services</span>
                <span style={{ display: "inline-flex", flexWrap: "wrap", gap: 4, alignItems: "center", marginTop: 4 }}>
                  {(a.services ?? []).map((s) => (
                    <span key={s} className="pill" style={{ display: "inline-flex", gap: 4, alignItems: "center" }}>
                      {s}
                      <button
                        type="button"
                        className="btn btn--sm"
                        style={{ padding: "0 4px", lineHeight: 1 }}
                        aria-label={`Remove ${s}`}
                        onClick={() => update(i, { services: (a.services ?? []).filter((x) => x !== s) })}
                      >
                        ×
                      </button>
                    </span>
                  ))}
                  <SearchableSelect
                    variant="field"
                    value=""
                    onChange={(s) => s && update(i, { services: [...(a.services ?? []).filter((x) => x !== s), s] })}
                    options={services.filter((s) => !(a.services ?? []).includes(s))}
                    withoutAll
                    creatable
                    allLabel={a.services?.length ? "Add another…" : "Every service"}
                    placeholder="Limit to a service…"
                  />
                </span>
              </div>

              {problems[i] && (
                <p style={{ fontSize: 12, margin: "8px 0 0", color: "var(--err-ink)" }}>{problems[i]}</p>
              )}
              {stopped && (
                <div className="alert alert--warn" style={{ marginTop: 12, marginBottom: 0 }}>
                  <strong>{a.key}</strong> has more than {loaded.limit} values, so it creates no more schemas. The ones it
                  has are kept up to date. It may hold an id rather than a type
                  {stopped.examples?.length > 0 && <>: {stopped.examples.join(", ")}</>}.{" "}
                  <button type="button" className="btn btn--link" disabled={!!busy || dirty || invalid} onClick={save}>
                    Try again
                  </button>
                </div>
              )}
            </div>
          );
        })}
      </div>

      {attributes.length < MAX && (
        <button
          type="button"
          className="btn"
          style={{ marginTop: 12 }}
          onClick={() => {
            const key = keys.includes(SUGGESTED) && !attributes.some((a) => a.key === SUGGESTED) ? SUGGESTED : "";
            setAttributes((cur) => [...cur, { key, kinds: ["consumer", "producer"] }]);
            touched();
          }}
        >
          Add an attribute
        </button>
      )}

      <h3 style={{ fontSize: 14, fontWeight: 600, margin: "24px 0 4px" }}>Names that mean the same</h3>
      <p className="muted" style={{ fontSize: 13, margin: "0 0 10px", lineHeight: 1.55 }}>
        When two services name one type differently, point the value at the schema it belongs to. Upper and lower case do
        not matter.
      </p>
      <div style={{ display: "flex", flexDirection: "column", gap: 8 }}>
        {aliases.map((r, i) => (
          <div key={i} data-testid="schema-alias-row">
            <div style={{ display: "flex", gap: 8, alignItems: "center", flexWrap: "wrap" }}>
              <input
                className="search__input"
                value={r.value}
                onChange={(e) => updateAlias(i, { value: e.target.value })}
                placeholder="OrderCreated"
                aria-label="Value in the telemetry"
                maxLength={200}
                style={{ width: 240 }}
              />
              <span className="muted" style={{ fontSize: 13 }}>
                is
              </span>
              <SearchableSelect
                variant="field"
                value={r.name}
                onChange={(v) => updateAlias(i, { name: v })}
                options={names}
                withoutAll
                creatable
                allLabel="Pick a schema…"
                placeholder="Type a schema name…"
                createLabel={(typed) => `Use “${typed}”`}
              />
              <button
                type="button"
                className="btn"
                style={{ marginLeft: "auto" }}
                aria-label={`Remove ${r.value || "this name"}`}
                onClick={() => {
                  setAliases((cur) => cur.filter((_, j) => j !== i));
                  touched();
                }}
              >
                Remove
              </button>
            </div>
            {aliasProblems[i] && (
              <p style={{ fontSize: 12, margin: "4px 0 0", color: "var(--err-ink)" }}>{aliasProblems[i]}</p>
            )}
          </div>
        ))}
      </div>
      <button
        type="button"
        className="btn"
        style={{ marginTop: aliases.length > 0 ? 10 : 0 }}
        onClick={() => {
          setAliases((cur) => [...cur, { value: "", name: "" }]);
          touched();
        }}
      >
        Add a name
      </button>

      <h3 style={{ fontSize: 14, fontWeight: 600, margin: "24px 0 4px" }}>Where the trace stops</h3>
      <p className="muted" style={{ fontSize: 13, margin: "0 0 10px", lineHeight: 1.55 }}>
        When one service sends a schema and another receives it without a trace between them, the{" "}
        <Link to="/topology?view=schemas">schema topology</Link> assumes a dependency, if it was received within this
        time. A queue needs an hour at most, a nightly batch a day.
      </p>
      <select
        className="search__input"
        value={within}
        onChange={(e) => {
          setWithin(Number(e.target.value));
          touched();
        }}
        aria-label="Longest time between sending and receiving"
        style={{ width: 240 }}
      >
        {windowChoices(within).map((h) => (
          <option key={h} value={h}>
            {windowLabel(h)}
          </option>
        ))}
      </select>

      {removedKeys.length > 0 && (
        <p className="muted" style={{ fontSize: 13, margin: "16px 0 0", lineHeight: 1.55 }}>
          Schemas found only through {removedKeys.map((a) => a.key).join(", ")} are removed when you save, except those
          somebody has added something to.
        </p>
      )}
      {error && <div className="alert alert--error" style={{ marginTop: 12 }}>{error}</div>}
      <div style={{ display: "flex", alignItems: "center", gap: 10, marginTop: 18 }}>
        <button type="button" className="btn btn--primary" disabled={!dirty || !!busy || invalid} onClick={save}>
          {busy === "save" ? "Saving…" : "Save"}
        </button>
        <button
          type="button"
          className="btn"
          disabled={!!busy || invalid || attributes.length === 0}
          onClick={() => run("preview", async () => setPreview(await api.previewSchemaDiscovery(wire)))}
        >
          {busy === "preview" ? "Reading…" : "Show what it finds"}
        </button>
        {saved && !dirty ? (
          <span className="muted" style={{ fontSize: 12 }}>{saved}</span>
        ) : (
          !dirty &&
          loaded.last_run_at &&
          attributes.length > 0 && (
            <span className="muted" style={{ fontSize: 12 }}>Last read {formatRelative(loaded.last_run_at)}.</span>
          )
        )}
      </div>

      {preview && <Preview preview={preview} />}

      {(loaded.ignored?.length ?? 0) > 0 && (
        <>
          <h3 style={{ fontSize: 14, fontWeight: 600, margin: "28px 0 4px" }}>Deleted schemas</h3>
          <p className="muted" style={{ fontSize: 13, margin: "0 0 10px", lineHeight: 1.55 }}>
            These are still in the telemetry and are left out of the catalogue because somebody deleted them.
          </p>
          <table className="table">
            <tbody>
              {loaded.ignored!.map((n) => (
                <tr key={n.name}>
                  <td className="mono">{n.name}</td>
                  <td className="muted">deleted {formatRelative(n.created_at)}</td>
                  <td className="num">
                    <button
                      type="button"
                      className="btn btn--link"
                      disabled={!!busy}
                      aria-label={`Bring back ${n.name}`}
                      onClick={() =>
                        run("restore", async () => {
                          await api.restoreIgnoredSchema(n.name);
                          setLoaded((cur) => cur && { ...cur, ignored: cur.ignored?.filter((x) => x.name !== n.name) });
                        })
                      }
                    >
                      Bring back
                    </button>
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </>
      )}
    </div>
  );
}

function Preview({ preview }: { preview: SchemaDiscoveryPreview }) {
  const total = Object.values(preview.totals ?? {}).reduce((a, b) => a + b, 0);
  const over = Object.entries(preview.totals ?? {}).filter(([, n]) => n > preview.limit);
  return (
    <div style={{ marginTop: 18 }} data-testid="schema-preview">
      <p className="muted" style={{ fontSize: 13, margin: "0 0 8px" }}>
        {total === 0
          ? `Nothing in the last ${preview.days} days. Check the attribute and the kinds of span it is read on.`
          : `${total} schema${total === 1 ? "" : "s"} in the last ${preview.days} days${
              total > preview.values.length ? `, the ${preview.values.length} most used shown` : ""
            }.`}
      </p>
      {over.map(([key, n]) => (
        <div key={key} className="alert alert--warn">
          <strong>{key}</strong> has {n} values and at most {preview.limit} become schemas. It may hold an id rather than
          a type.
        </div>
      ))}
      {total > 0 && (
        <div className="card" style={{ maxHeight: 360, overflow: "auto" }}>
          <table className="table">
            <thead>
              <tr>
                <th>Schema</th>
                <th>Attribute</th>
                <th>Services</th>
                <th className="num">Spans</th>
              </tr>
            </thead>
            <tbody>
              {preview.values.map((v) => (
                <tr key={`${v.attribute}|${v.name}`}>
                  <td className="mono" style={{ overflowWrap: "anywhere" }}>
                    {v.name}
                    {(v.values?.length ?? 0) > 0 && <div className="muted">sent as {v.values!.join(", ")}</div>}
                  </td>
                  <td className="mono muted">{v.attribute}</td>
                  <td>
                    {v.services.slice(0, 3).join(", ")}
                    {v.services.length > 3 && ` and ${v.services.length - 3} more`}
                    <div className="muted" style={{ fontSize: 12 }}>
                      {v.directions.map((d) => DIRECTION_VERB[d]).join(", ")}
                    </div>
                  </td>
                  <td className="num">{v.spans.toLocaleString()}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
    </div>
  );
}
