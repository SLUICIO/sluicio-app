// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//
// System settings → Schema registries: where the organization keeps its
// message contracts (issue #44). Sluicio reads them into the schema
// catalogue and never writes to them. The server validates, reads and
// keeps the credential; this page edits the connections and shows how the
// last sync went.

import { useCallback, useEffect, useId, useRef, useState } from "react";
import { Link } from "react-router-dom";
import { api } from "../api/client";
import type { SchemaRegistry, SchemaRegistryGroup } from "../api/types";
import { formatRelative } from "../lib/format";
import { useFocusFirstInvalid } from "../lib/requiredFields";
import {
  intervalChoices,
  intervalLabel,
  needsSecret,
  registryForm,
  registryProblems,
  registryWire,
  syncSummary,
  type RegistryForm,
} from "../lib/schemaRegistries";
import FieldProblem from "./FieldProblem";
import { EditDrawer } from "./primitives";
import SearchableSelect from "./SearchableSelect";

const message = (e: unknown) => String((e as Error).message ?? e);
const POLL_MS = 1500;

export default function SchemaRegistrySettings() {
  const [rows, setRows] = useState<SchemaRegistry[] | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [editing, setEditing] = useState<"new" | SchemaRegistry | null>(null);
  const [dirty, setDirty] = useState(false);

  const load = useCallback(
    () =>
      api
        .listSchemaRegistries()
        .then((r) => setRows(r.registries ?? []))
        .catch((e) => setError(message(e))),
    [],
  );
  useEffect(() => void load(), [load]);

  // A sync runs on its own; the page follows it until it is done.
  const syncing = rows?.some((r) => r.syncing) ?? false;
  useEffect(() => {
    if (!syncing) return;
    const t = window.setInterval(load, POLL_MS);
    return () => window.clearInterval(t);
  }, [syncing, load]);

  const act = async (fn: () => Promise<unknown>) => {
    setError(null);
    try {
      await fn();
      await load();
    } catch (e) {
      setError(message(e));
    }
  };
  const remove = (r: SchemaRegistry) => {
    if (
      !confirm(
        `Delete the connection to "${r.name}"? Its schemas that nothing uses go with it. The ones a service, a map or the telemetry points at stay in the catalogue, marked as removed.`,
      )
    )
      return;
    void act(() => api.deleteSchemaRegistry(r.id));
  };

  if (!rows) return error ? <div className="alert alert--error">{error}</div> : null;
  return (
    <div style={{ maxWidth: 720 }} data-testid="schema-registry-settings">
      <p className="muted" style={{ fontSize: 13, marginBottom: 18, lineHeight: 1.55 }}>
        Registries where you keep your message contracts. Sluicio reads every version of their schemas into the{" "}
        <Link to="/schemas">catalogue</Link> and keeps them up to date; they are changed in the registry, and Sluicio
        never writes to it. It reads{" "}
        <a href="https://xregistry.io" target="_blank" rel="noreferrer">
          xRegistry
        </a>{" "}
        1.0: from its API, or from a document that holds the whole registry.
      </p>
      {error && <div className="alert alert--error">{error}</div>}

      <div style={{ display: "flex", flexDirection: "column", gap: 12 }}>
        {rows.length === 0 && (
          <span className="muted" style={{ fontSize: 13 }}>
            No registries connected.
          </span>
        )}
        {rows.map((r) => (
          <RegistryCard
            key={r.id}
            registry={r}
            onSync={() => act(() => api.syncSchemaRegistry(r.id))}
            onEdit={() => setEditing(r)}
            onDelete={() => remove(r)}
          />
        ))}
      </div>
      <button type="button" className="btn btn--primary" style={{ marginTop: 14 }} onClick={() => setEditing("new")}>
        Connect a registry
      </button>

      {editing && (
        <EditDrawer
          title={editing === "new" ? "Connect a registry" : `Edit · ${editing.name}`}
          onClose={() => setEditing(null)}
          dirty={dirty}
        >
          <RegistryEditor
            initial={editing === "new" ? null : editing}
            onCancel={() => setEditing(null)}
            onSaved={() => {
              setEditing(null);
              setDirty(false);
              void load();
            }}
            onDirtyChange={setDirty}
          />
        </EditDrawer>
      )}
    </div>
  );
}

// ── one connection ──────────────────────────────────────────────────────
function RegistryCard({
  registry: r,
  onSync,
  onEdit,
  onDelete,
}: {
  registry: SchemaRegistry;
  onSync: () => void;
  onEdit: () => void;
  onDelete: () => void;
}) {
  const res = r.last_result;
  const schemasLink = (text: string, origin: string) => (
    <Link to={`/schemas?origin=${origin}&q=${encodeURIComponent(r.name)}`}>{text}</Link>
  );
  return (
    <div className="rounded-lg border bg-surface-2" style={{ borderColor: "var(--border)", padding: 12 }} data-testid="schema-registry">
      <div style={{ display: "flex", gap: 10, alignItems: "flex-start", flexWrap: "wrap" }}>
        <div style={{ minWidth: 0, flex: "1 1 260px" }}>
          <div className="font-medium">{r.name}</div>
          <div className="muted" style={{ fontSize: 12, overflowWrap: "anywhere" }}>
            {r.source === "upload" ? "An uploaded document" : <span className="mono">{r.url}</span>}
            {r.source === "document" && " · document"}
            {" · "}
            {r.groups.length === 0 ? "every group" : r.groups.join(", ")}
            {r.source !== "upload" && ` · ${intervalLabel(r.interval_minutes).toLowerCase()}`}
          </div>
        </div>
        <div style={{ display: "flex", gap: 6 }}>
          <button type="button" className="btn" onClick={onSync} disabled={r.syncing}>
            {r.syncing ? "Syncing…" : "Sync now"}
          </button>
          <button type="button" className="btn" onClick={onEdit} aria-label={`Edit ${r.name}`}>
            Edit
          </button>
          <button type="button" className="btn" onClick={onDelete} aria-label={`Delete ${r.name}`}>
            Delete
          </button>
        </div>
      </div>

      <div style={{ fontSize: 13, marginTop: 10 }}>
        {r.schemas > 0 ? schemasLink(`${r.schemas} schema version${r.schemas === 1 ? "" : "s"}`, "registry") : <span className="muted">No schemas yet</span>}
        {r.removed > 0 && <> · {schemasLink(`${r.removed} no longer in the registry`, "removed")}</>}
        {r.last_success_at && (
          <span className="muted">
            {" "}
            · synced {formatRelative(r.last_success_at)}, {syncSummary(r)}
          </span>
        )}
        {!!res?.messages && (
          <div className="muted" style={{ marginTop: 4 }}>
            {res.messages} message definition{res.messages === 1 ? "" : "s"}. Where they match your telemetry, a suggestion
            appears under <Link to="/proposals">Proposals</Link>.
          </div>
        )}
      </div>

      {r.last_error && !r.syncing && (
        <div className="alert alert--error" style={{ marginTop: 10, marginBottom: 0 }}>
          The last sync failed{r.last_attempt_at ? ` ${formatRelative(r.last_attempt_at)}` : ""}: {r.last_error}. The schemas
          stay as they were.
        </div>
      )}
      {!r.last_error && res && res.collision_count > 0 && (
        <Remarks
          title={`${res.collision_count} left out: the catalogue already has another schema with the name and version`}
          items={res.collisions.map((c) => `${c.name} ${c.version}, from ${c.group}: ${c.with ? `${c.with} has it` : "added by hand"}`)}
          total={res.collision_count}
        />
      )}
      {!r.last_error && res && res.problem_count > 0 && (
        <Remarks title={`${res.problem_count} could not be read in full`} items={res.problems} total={res.problem_count} />
      )}
    </div>
  );
}

function Remarks({ title, items, total }: { title: string; items: string[]; total: number }) {
  return (
    <details style={{ marginTop: 10, fontSize: 13 }}>
      <summary style={{ cursor: "pointer", color: "var(--warn-ink)" }}>{title}</summary>
      <ul className="muted" style={{ margin: "6px 0 0", paddingLeft: 18, overflowWrap: "anywhere" }}>
        {items.map((x) => (
          <li key={x}>{x}</li>
        ))}
        {total > items.length && <li>and {total - items.length} more</li>}
      </ul>
    </details>
  );
}

// ── editor ──────────────────────────────────────────────────────────────
function RegistryEditor({
  initial,
  onCancel,
  onSaved,
  onDirtyChange,
}: {
  initial: SchemaRegistry | null;
  onCancel: () => void;
  onSaved: () => void;
  onDirtyChange: (dirty: boolean) => void;
}) {
  const [form, setForm] = useState<RegistryForm>(() => registryForm(initial));
  const [groups, setGroups] = useState<SchemaRegistryGroup[] | null>(null);
  const [busy, setBusy] = useState<"" | "groups" | "save">("");
  const [error, setError] = useState<string | null>(null);
  const [groupsError, setGroupsError] = useState<string | null>(null);
  // Marked from the first stopped save on, and worked out from the form, so
  // a field loses its mark as soon as it is filled in.
  const [show, setShow] = useState(false);
  const { ref, focusFirstInvalid } = useFocusFirstInvalid<HTMLFormElement>();
  const fileRef = useRef<HTMLInputElement>(null);
  const id = useId();

  // The document itself can be megabytes; its name says it was picked.
  const snapshot = JSON.stringify({ ...form, document: "" });
  const start = useRef(snapshot);
  const dirty = snapshot !== start.current;
  useEffect(() => onDirtyChange(dirty), [dirty, onDirtyChange]);
  useEffect(() => () => onDirtyChange(false), [onDirtyChange]);

  const set = (patch: Partial<RegistryForm>) => {
    setForm((f) => ({ ...f, ...patch }));
    // What was listed is another registry's once the address changes.
    if ("url" in patch || "source" in patch || "document" in patch) {
      setGroups(null);
      setGroupsError(null);
    }
  };
  const all = registryProblems(form, initial);
  const problems = show ? all : {};
  const mark = (key: keyof typeof all) =>
    problems[key] ? { "aria-invalid": true, "aria-describedby": `${id}-${key}` } : {};
  const upload = form.source === "upload";

  const listGroups = async () => {
    if (Object.keys(all).some((k) => k !== "name")) {
      setShow(true);
      focusFirstInvalid();
      return;
    }
    setBusy("groups");
    setGroupsError(null);
    try {
      const r = await api.schemaRegistryGroups({ ...registryWire(form), ...(initial ? { id: initial.id } : {}) });
      setGroups(r.groups ?? []);
    } catch (e) {
      setGroupsError(message(e));
    } finally {
      setBusy("");
    }
  };

  const pick = async (file: File | undefined) => {
    if (!file) return;
    set({ fileName: file.name, document: await file.text() });
  };

  const save = async () => {
    if (Object.keys(all).length > 0) {
      setShow(true);
      focusFirstInvalid();
      return;
    }
    setBusy("save");
    setError(null);
    try {
      const body = registryWire(form);
      await (initial ? api.updateSchemaRegistry(initial.id, body) : api.createSchemaRegistry(body));
      onSaved();
    } catch (e) {
      setError(message(e));
      setBusy("");
    }
  };

  const label = (g: string) => {
    const x = groups?.find((y) => y.id === g);
    return x ? `${x.name && x.name !== x.id ? `${x.name} (${x.id})` : x.id} · ${x.schemas}` : g;
  };

  return (
    <form
      ref={ref}
      className="form"
      noValidate
      onSubmit={(e) => {
        e.preventDefault();
        void save();
      }}
    >
      {error && <div className="alert alert--error">{error}</div>}
      <div>
        <label className="form__label">
          Name
          <input className="search__input" value={form.name} onChange={(e) => set({ name: e.target.value })} placeholder="Contracts" autoFocus {...mark("name")} />
        </label>
        <FieldProblem id={`${id}-name`} message={problems.name} />
      </div>

      <label className="form__label">
        Read from
        <select className="search__input" value={form.source} onChange={(e) => set({ source: e.target.value as RegistryForm["source"] })}>
          <option value="api">The registry&rsquo;s API</option>
          <option value="document">A document at an address</option>
          <option value="upload">A document I upload</option>
        </select>
        <span className="form__hint">
          {form.source === "api"
            ? "Reads the registry at each sync, and only the versions that changed."
            : form.source === "document"
              ? "One JSON file that holds the registry, as GET /export returns it, for example in a repository."
              : "For a registry this instance cannot reach. Upload it again when the registry has changed."}
        </span>
      </label>

      {upload ? (
        <div>
          <div className="form__label">
            Document
            <div style={{ display: "flex", gap: 10, alignItems: "center", flexWrap: "wrap" }}>
              <button type="button" className="btn" onClick={() => fileRef.current?.click()} {...mark("document")}>
                Choose a file…
              </button>
              <span className="muted" style={{ fontSize: 13 }}>
                {form.fileName || (initial?.document_set ? "The document from before is kept." : "No file chosen.")}
              </span>
              <input
                ref={fileRef}
                type="file"
                accept="application/json,.json"
                aria-label="Registry document"
                style={{ display: "none" }}
                onChange={(e) => {
                  void pick(e.target.files?.[0]);
                  e.target.value = "";
                }}
              />
            </div>
          </div>
          <FieldProblem id={`${id}-document`} message={problems.document} />
        </div>
      ) : (
        <>
          <div>
            <label className="form__label">
              Address
              <input
                className="search__input"
                type="url"
                inputMode="url"
                value={form.url}
                onChange={(e) => set({ url: e.target.value })}
                placeholder={form.source === "api" ? "https://registry.example.com" : "https://example.com/contracts/export.json"}
                {...mark("url")}
              />
            </label>
            <FieldProblem id={`${id}-url`} message={problems.url} />
          </div>
          <label className="form__label">
            Signs in with
            <select className="search__input" value={form.auth} onChange={(e) => set({ auth: e.target.value as RegistryForm["auth"] })}>
              <option value="none">Nothing</option>
              <option value="bearer">A bearer token</option>
              <option value="header">A key in a header</option>
            </select>
          </label>
          {form.auth === "header" && (
            <div>
              <label className="form__label">
                Header
                <input className="search__input" value={form.auth_header} onChange={(e) => set({ auth_header: e.target.value })} placeholder="X-API-Key" {...mark("auth_header")} />
              </label>
              <FieldProblem id={`${id}-auth_header`} message={problems.auth_header} />
            </div>
          )}
          {form.auth !== "none" && (
            <div>
              <label className="form__label">
                {form.auth === "bearer" ? "Token" : "Key"}
                <input
                  className="search__input"
                  type="password"
                  autoComplete="new-password"
                  value={form.secret}
                  onChange={(e) => set({ secret: e.target.value })}
                  placeholder={needsSecret(form, initial) ? "" : "Leave empty to keep the one that is saved"}
                  {...mark("secret")}
                />
              </label>
              <FieldProblem id={`${id}-secret`} message={problems.secret} />
            </div>
          )}
        </>
      )}

      <div className="form__label">
        Schema groups
        <div style={{ display: "flex", flexWrap: "wrap", gap: 6, alignItems: "center" }}>
          {form.groups.map((g) => (
            <span key={g} className="badge" style={{ display: "inline-flex", gap: 4, alignItems: "center" }}>
              {g}
              <button
                type="button"
                className="btn btn--sm"
                style={{ padding: "0 4px", lineHeight: 1 }}
                aria-label={`Remove ${g}`}
                onClick={() => set({ groups: form.groups.filter((x) => x !== g) })}
              >
                ×
              </button>
            </span>
          ))}
          <SearchableSelect
            variant="field"
            value=""
            onChange={(g) => g && set({ groups: [...form.groups.filter((x) => x !== g), g].sort() })}
            options={(groups ?? []).map((g) => g.id).filter((g) => !form.groups.includes(g))}
            labelFor={label}
            withoutAll
            creatable
            allLabel={form.groups.length > 0 ? "Add another…" : "Every group"}
            placeholder="Limit to a group…"
          />
          <button type="button" className="btn" onClick={() => void listGroups()} disabled={busy !== ""}>
            {busy === "groups" ? "Asking…" : "Test and list groups"}
          </button>
        </div>
        {groupsError && <span className="form__problem">{groupsError}</span>}
        {groups && (
          <span className="form__hint" role="status">
            {groups.length === 0
              ? "The registry answers, and has no schema groups."
              : `The registry answers: ${groups.length} group${groups.length === 1 ? "" : "s"}, ${groups.reduce((n, g) => n + g.schemas, 0)} schemas.`}
          </span>
        )}
      </div>

      {!upload && (
        <label className="form__label">
          Syncs
          <select className="search__input" value={form.interval_minutes} onChange={(e) => set({ interval_minutes: Number(e.target.value) })}>
            {intervalChoices(initial?.interval_minutes ?? 60).map((m) => (
              <option key={m} value={m}>
                {intervalLabel(m)}
              </option>
            ))}
          </select>
        </label>
      )}

      <div className="form__label">
        Other servers it may read schemas from
        <div style={{ display: "flex", flexWrap: "wrap", gap: 6, alignItems: "center" }}>
          {form.allowed_hosts.map((h) => (
            <span key={h} className="badge" style={{ display: "inline-flex", gap: 4, alignItems: "center" }}>
              {h}
              <button
                type="button"
                className="btn btn--sm"
                style={{ padding: "0 4px", lineHeight: 1 }}
                aria-label={`Remove ${h}`}
                onClick={() => set({ allowed_hosts: form.allowed_hosts.filter((x) => x !== h) })}
              >
                ×
              </button>
            </span>
          ))}
          <SearchableSelect
            variant="field"
            value=""
            onChange={(h) => h && set({ allowed_hosts: [...form.allowed_hosts.filter((x) => x !== h), h].sort() })}
            options={[]}
            withoutAll
            creatable
            createLabel={(typed) => `Allow “${typed}”`}
            allLabel={form.allowed_hosts.length > 0 ? "Add another…" : "None"}
            placeholder="schemas.example.com"
          />
        </div>
        <span className="form__hint">
          A registry can say that a schema is kept on another server. It is read from there only if the server is listed
          here, and never with the registry&rsquo;s {form.auth === "bearer" ? "token" : "key"}.
        </span>
      </div>

      <div className="form__actions">
        <button type="button" className="btn" onClick={onCancel}>
          Cancel
        </button>
        <button type="submit" className="btn btn--primary" disabled={busy !== ""}>
          {busy === "save" ? "Saving…" : initial ? "Save and sync" : "Connect and sync"}
        </button>
      </div>
    </form>
  );
}
