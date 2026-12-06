// SPDX-License-Identifier: Apache-2.0
//
// RBAC role matrix — what a viewer must NOT be able to do. The suite
// provisions a dedicated viewer member through the real admin API (the
// user row is reused across runs via its fixed email), signs in as them,
// and probes the surfaces that leaked or lacked gates in the 2026-07
// RBAC review: the member list (recon payload), message-view mutations,
// and the general write surfaces.
import { test, expect, type APIRequestContext, type Browser } from "@playwright/test";
import { logIn } from "./fixtures";
import { requireEntitlement } from "./ee-gate";
import { encodeTraceExport } from "./otlp";
import crypto from "node:crypto";

const INGEST_URL = process.env.E2E_INGEST_URL || "http://localhost:4318";

const VIEWER_EMAIL = "e2e-rbac-viewer@sluicio.local";
const VIEWER_PASSWORD = "e2e-rbac-viewer-pw1";

// ensureViewer (idempotent): add the fixed viewer member via the admin
// session. 201 = created, 409 = user exists from an earlier run (then a
// membership add still happened or already exists — both fine).
async function ensureViewer(admin: APIRequestContext): Promise<void> {
  const res = await admin.post("/api/v1/settings/members", {
    data: { email: VIEWER_EMAIL, name: "E2E RBAC Viewer", password: VIEWER_PASSWORD, role: "viewer" },
  });
  if (!res.ok() && res.status() !== 409) {
    throw new Error(`could not provision viewer: ${res.status()}`);
  }
}

async function viewerContext(browser: Browser) {
  const page = await (await browser.newContext()).newPage();
  await logIn(page, VIEWER_EMAIL, VIEWER_PASSWORD);
  return page;
}

// stableIntegrations filters out the short-lived fixtures other tests in
// this suite create and delete mid-run ("E2E Scoped Integ" et al sort
// before the seed data, so a naive integs[0] can grab an integration that
// vanishes milliseconds later — the share test flaked exactly that way).
const EPHEMERAL_NAME = /^(E2E |Playwright-|Random-order)/;
function stableIntegrations<T extends { name: string }>(integs: T[]): T[] {
  return integs.filter((i) => !EPHEMERAL_NAME.test(i.name));
}

/**
 * An integration that genuinely has a member service, created for the
 * caller and returned with a cleanup.
 *
 * Both visibility tests below need one: an integration is visible to a
 * scoped viewer THROUGH its member services, so granting access to one
 * with no members grants access to nothing and the assertion cannot
 * pass. They used to find such an integration lying around, because
 * another spec leaked one on every run. That leak is fixed, so the
 * fixture has to be made deliberately rather than scavenged.
 */
async function makeIntegrationWithMember(admin: APIRequestContext, tag: string) {
  const svcs = (await (await admin.get("/api/v1/services?range=7d")).json()).services ?? [];
  const svc = (svcs as { service_name: string }[])[0]?.service_name;
  const stamp = `${tag}-${Date.now().toString(36)}`;
  if (!svc) return { id: "", cleanup: async () => {} };
  const res = await admin.post("/api/v1/integrations", {
    data: {
      slug: `rbac-fix-${stamp}`,
      // Deliberately NOT the "E2E " prefix: stableIntegrations filters
      // that out, and this one has to survive being picked.
      name: `RBAC fixture ${stamp}`,
      matchers: [{ operator: "equals", value: svc }],
    },
  });
  if (!res.ok()) return { id: "", cleanup: async () => {} };
  const id = (await res.json()).integration.id as string;
  return { id, cleanup: async () => { await admin.delete(`/api/v1/integrations/${id}`); } };
}

test.describe("RBAC — viewer restrictions", () => {
  test.beforeEach(async ({ page }) => {
    await logIn(page); // admin
    await ensureViewer(page.request);
  });

  test("viewer cannot read the member list", async ({ browser }) => {
    const page = await viewerContext(browser);
    const res = await page.request.get("/api/v1/settings/members");
    expect(res.status()).toBe(403);
  });

  test("viewer keeps private message views but cannot share them", async ({ browser }) => {
    const page = await viewerContext(browser);
    // Sharing with the whole org is an editor's call.
    const org = await page.request.post("/api/v1/message-views", {
      data: { name: "should-not-exist", visibility: "org", filters: [] },
    });
    expect(org.status()).toBe(403);
    // A private view is the viewer's own, so it is theirs to save.
    const mine = await page.request.post("/api/v1/message-views", {
      data: { name: `e2e private ${Date.now()}`, visibility: "private", filters: [] },
    });
    expect(mine.status()).toBe(201);
    const view = await mine.json();
    expect(view.visibility).toBe("private");
    expect(view.canManage).toBe(true);
    expect((await page.request.delete(`/api/v1/message-views/${view.id}`)).status()).toBe(204);
  });

  test("viewer cannot mutate config or reach admin surfaces", async ({ browser }) => {
    const page = await viewerContext(browser);
    const probes: Array<[string, Promise<{ status(): number }>]> = [
      ["POST /tags", page.request.post("/api/v1/tags", { data: { slug: "x", name: "x" } })],
      ["POST /integrations", page.request.post("/api/v1/integrations", { data: { name: "x" } })],
      ["POST /alert-rules", page.request.post("/api/v1/alert-rules", { data: { name: "x" } })],
      ["POST /ingest-keys", page.request.post("/api/v1/ingest-keys", { data: { name: "x" } })],
      ["PATCH /cell-settings/retention", page.request.patch("/api/v1/cell-settings/retention", { data: { logs_days: 14 } })],
      ["GET /audit-log", page.request.get("/api/v1/audit-log")],
      ["GET /operator/orgs", page.request.get("/api/v1/operator/orgs")],
    ];
    for (const [label, p] of probes) {
      expect((await p).status(), label).toBe(403);
    }
  });

  // An alert's webhook links to the trace it is about, in its
  // integration, and a link can be forwarded to anyone. Opening it is
  // the trace read itself, so the reader's own access decides: the admin
  // who may see it gets the trace, a viewer who may not gets what an
  // unknown trace gets.
  test("a trace link from an alert opens only for a reader who may see the trace", async ({ page, browser }) => {
    // The test sends its own trace into its own integration. Picking one
    // from whatever the estate held made it depend on what earlier tests
    // and the seed's timing left behind, and a run with nothing recent
    // failed on the lookup instead of on access.
    test.setTimeout(150_000);
    const admin = page.request;
    const stamp = Date.now().toString(36);
    const service = `e2e-tracelink-${stamp}`;
    const traceId = crypto.randomBytes(16).toString("hex");

    const keyRes = await admin.post("/api/v1/ingest-keys", {
      data: { name: `e2e-tracelink-${stamp}` },
      failOnStatusCode: false,
    });
    expect(keyRes.ok(), `could not mint an ingest key (${keyRes.status()})`).toBeTruthy();
    const key = (await keyRes.json()).key as string;
    const sent = await admin.post(`${INGEST_URL}/v1/traces`, {
      headers: { Authorization: `Bearer ${key}`, "Content-Type": "application/x-protobuf" },
      data: encodeTraceExport(service, [{ name: "e2e.tracelink", traceId }]),
      failOnStatusCode: false,
    });
    expect(sent.ok(), `ingest failed: ${sent.status()}`).toBeTruthy();

    const mk = await admin.post("/api/v1/integrations", {
      data: {
        slug: `trace-link-${stamp}`,
        name: `Trace Link ${stamp}`,
        matchers: [{ attribute: "service.name", operator: "equals", value: service }],
      },
    });
    expect(mk.ok(), `creating the integration failed: ${mk.status()}`).toBeTruthy();
    const integId = (await mk.json()).integration.id as string;

    try {
      const link = `/api/v1/traces/${traceId}?integration=${integId}`;
      // Ingest and membership both land asynchronously.
      await expect
        .poll(async () => (await admin.get(link)).status(), { timeout: 90_000 })
        .toBe(200);

      const viewer = await viewerContext(browser);
      expect((await viewer.request.get(link)).status()).toBe(404);
      await viewer.goto(`/traces/${traceId}?integration=${integId}`);
      await expect(viewer.getByTestId("trace-not-found")).toBeVisible();
    } finally {
      await admin.delete(`/api/v1/integrations/${integId}`);
    }
  });

  test("group-less viewer sees no services (deny-by-default visibility)", async ({ browser }) => {
    const page = await viewerContext(browser);
    const res = await page.request.get("/api/v1/services");
    expect(res.ok()).toBeTruthy();
    const { services } = await res.json();
    expect(services ?? []).toHaveLength(0);
  });
});

// ── Resource ⇄ group attachment (RBAC v2 phase 1, CE surface) ──────────
//
// The Community visibility grant: attach a group to an integration or
// system as viewer → members see the resource + its member services.
// Not entitlement-gated. Uses a throwaway group + the shared viewer.

test.describe("RBAC — attach groups to integrations & systems (CE)", () => {
  test.describe.configure({ mode: "serial" });

  const GROUP_SLUG = "e2e-attach-scope";
  const ATTACH_VIEWER_EMAIL = "e2e-attach-viewer@sluicio.local";
  const ATTACH_VIEWER_PASSWORD = "e2e-attach-viewer-pw1";

  async function ensureAttachViewer(admin: APIRequestContext): Promise<string> {
    const res = await admin.post("/api/v1/settings/members", {
      data: { email: ATTACH_VIEWER_EMAIL, name: "E2E Attach Viewer", password: ATTACH_VIEWER_PASSWORD, role: "viewer" },
    });
    if (!res.ok() && res.status() !== 409) throw new Error(`provision attach viewer: ${res.status()}`);
    const members = await (await admin.get("/api/v1/settings/members")).json();
    return (members.members ?? []).find(
      (m: { user: { email: string; id: string } }) => m.user.email === ATTACH_VIEWER_EMAIL,
    )?.user.id;
  }

  async function attachViewerContext(browser: Browser) {
    const page = await (await browser.newContext()).newPage();
    await logIn(page, ATTACH_VIEWER_EMAIL, ATTACH_VIEWER_PASSWORD);
    return page;
  }

  async function resetAttachGroup(admin: APIRequestContext): Promise<string> {
    const list = await (await admin.get("/api/v1/settings/groups")).json();
    for (const g of list.groups ?? []) {
      if (g.slug === GROUP_SLUG) await admin.delete(`/api/v1/settings/groups/${g.id}`);
    }
    const created = await admin.post("/api/v1/settings/groups", {
      data: { slug: GROUP_SLUG, name: "E2E Attach Scope" },
    });
    expect(created.ok()).toBeTruthy();
    return (await created.json()).id;
  }

  test.beforeEach(async ({ page }) => {
    await logIn(page); // admin
  });

  // Cleared by the afterEach below so the fixture never outlives its test.
  let attachCleanup: (() => Promise<void>) | null = null;
  test.afterEach(async () => {
    if (attachCleanup) await attachCleanup();
    attachCleanup = null;
  });

  test("attaching a group to an integration grants members view of it + its services", async ({ page, browser }) => {
    const admin = page.request;
    const gid = await resetAttachGroup(admin);
    const uid = await ensureAttachViewer(admin);
    await admin.post(`/api/v1/settings/groups/${gid}/members`, { data: { user_id: uid, role: "viewer" } });

    // An integration with a real member service, made for this test —
    // visibility flows through members, so one without them grants
    // nothing and the assertion below could never pass.
    const fixture = await makeIntegrationWithMember(admin, "attach");
    test.skip(!fixture.id, "cell has no services to build an integration from");
    attachCleanup = fixture.cleanup;
    const target = { id: fixture.id };

    // Attach → viewer sees the integration; detach → viewer sees nothing.
    expect((await admin.put(`/api/v1/integrations/${target.id}/groups`, { data: { group_ids: [gid] } })).ok()).toBeTruthy();
    const viewer = await attachViewerContext(browser);
    const seen = (await (await viewer.request.get("/api/v1/integrations?range=30d")).json()).integrations ?? [];
    expect(seen.map((i: { id: string }) => i.id)).toContain(target.id);

    // Read-back on the admin side lists the group.
    const attached = (await (await admin.get(`/api/v1/integrations/${target.id}/groups`)).json()).groups ?? [];
    expect(attached.map((g: { group_id: string }) => g.group_id)).toContain(gid);

    // View only: the viewer still cannot mutate the integration.
    expect((await viewer.request.put(`/api/v1/integrations/${target.id}`, { data: { name: "x", description: "" } })).status()).toBe(403);
    // And cannot edit the attachment itself.
    expect((await viewer.request.put(`/api/v1/integrations/${target.id}/groups`, { data: { group_ids: [] } })).status()).toBe(403);

    // Detach → back to nothing.
    expect((await admin.put(`/api/v1/integrations/${target.id}/groups`, { data: { group_ids: [] } })).ok()).toBeTruthy();
    const seenAfter = (await (await viewer.request.get("/api/v1/integrations?range=30d")).json()).integrations ?? [];
    expect(seenAfter.map((i: { id: string }) => i.id)).not.toContain(target.id);
  });

  test("attaching a group to a system grants members view of its services", async ({ page, browser }) => {
    const admin = page.request;
    const gid = await resetAttachGroup(admin);
    const uid = await ensureAttachViewer(admin);
    await admin.post(`/api/v1/settings/groups/${gid}/members`, { data: { user_id: uid, role: "viewer" } });

    const systems = (await (await admin.get("/api/v1/systems")).json()).systems ?? [];
    const target = systems.find((s: { members?: unknown[]; member_count?: number }) =>
      (s.members ?? []).length > 0 || (s.member_count ?? 0) > 0);
    test.skip(!target, "cell has no system with member services");

    expect((await admin.put(`/api/v1/systems/${target.id}/groups`, { data: { group_ids: [gid] } })).ok()).toBeTruthy();
    const viewer = await attachViewerContext(browser);
    const visibleServices = (await (await viewer.request.get("/api/v1/services?range=30d")).json()).services ?? [];
    expect(visibleServices.length).toBeGreaterThan(0);

    // Cleanup attachment.
    await admin.put(`/api/v1/systems/${target.id}/groups`, { data: { group_ids: [] } });
  });

  test("foreign group ids are rejected", async ({ page }) => {
    const admin = page.request;
    const gid = await resetAttachGroup(admin);
    void gid;
    const integs = stableIntegrations(
      (await (await admin.get("/api/v1/integrations?range=30d")).json()).integrations ?? [],
    );
    test.skip(integs.length === 0, "cell has no integrations");
    const bogus = "00000000-0000-0000-0000-00000000dead";
    const res = await admin.put(`/api/v1/integrations/${integs[0].id}/groups`, {
      data: { group_ids: [bogus] },
    });
    expect(res.status()).toBe(400);
  });
});

// ── Expression access policies (Enterprise rbac_advanced) ──────────────
//
// Drives the whole real stack — create an expression policy via the admin
// API, scope a viewer to it through a group, and assert the viewer sees
// exactly the services the boolean tree grants (and is denied the rest,
// including the per-service trace gate). Expectations are derived from the
// cell's live catalog, so the suite adapts to whatever data is present and
// self-skips when there isn't enough.

const EXPR_VIEWER_EMAIL = "e2e-expr-viewer@sluicio.local";
const EXPR_VIEWER_PASSWORD = "e2e-expr-viewer-pw1";
const EXPR_GROUP_SLUG = "e2e-expr-scope";

async function serviceNames(api: APIRequestContext): Promise<string[]> {
  const res = await api.get("/api/v1/services?range=30d");
  const { services } = await res.json();
  return (services ?? []).map((s: { service_name: string }) => s.service_name);
}

// resetExprGroup deletes any prior run's group (clearing its policies +
// members) and creates a fresh one, returning its id.
async function resetExprGroup(admin: APIRequestContext): Promise<string> {
  const list = await (await admin.get("/api/v1/settings/groups")).json();
  for (const g of list.groups ?? []) {
    if (g.slug === EXPR_GROUP_SLUG) await admin.delete(`/api/v1/settings/groups/${g.id}`);
  }
  const created = await admin.post("/api/v1/settings/groups", {
    data: { slug: EXPR_GROUP_SLUG, name: "E2E Expr Scope" },
  });
  expect(created.ok()).toBeTruthy();
  return (await created.json()).id;
}

// bindExprViewer ensures the expression viewer exists and is a member of
// the given group.
async function bindExprViewer(admin: APIRequestContext, groupId: string): Promise<void> {
  const add = await admin.post("/api/v1/settings/members", {
    data: { email: EXPR_VIEWER_EMAIL, name: "E2E Expr Viewer", password: EXPR_VIEWER_PASSWORD, role: "viewer" },
  });
  if (!add.ok() && add.status() !== 409) throw new Error(`provision expr viewer: ${add.status()}`);
  const members = await (await admin.get("/api/v1/settings/members")).json();
  const uid = (members.members ?? []).find(
    (m: { user: { email: string; id: string } }) => m.user.email === EXPR_VIEWER_EMAIL,
  )?.user.id;
  expect(uid, "expr viewer user id").toBeTruthy();
  await admin.post(`/api/v1/settings/groups/${groupId}/members`, { data: { user_id: uid, role: "viewer" } });
}

test.describe("RBAC — expression access policies (EE)", () => {
  // Serial: these share one viewer + group slug, so they must not race
  // (a parallel resetExprGroup would delete another test's group mid-run).
  test.describe.configure({ mode: "serial" });

  let aServices: string[] = [];

  test.beforeEach(async ({ page }) => {
    await logIn(page); // admin
    aServices = (await serviceNames(page.request)).filter((n) => n.startsWith("a")).sort();
  });

  test("service-name prefix scopes a viewer to exactly the matching services", async ({ page, browser }) => {
    await requireEntitlement(page, "rbac_advanced");
    test.skip(aServices.length < 1, "cell has no services starting with 'a'");

    const gid = await resetExprGroup(page.request);
    const policy = await page.request.post(`/api/v1/settings/groups/${gid}/policies`, {
      data: { kind: "expression", conditions: { match: "prefix", value: "a" } },
    });
    expect(policy.ok()).toBeTruthy();
    await bindExprViewer(page.request, gid);

    const viewer = await (await browser.newContext()).newPage();
    await logIn(viewer, EXPR_VIEWER_EMAIL, EXPR_VIEWER_PASSWORD);
    const visible = (await serviceNames(viewer.request)).sort();
    expect(visible).toEqual(aServices);

    // A non-matching service's per-service route is gated (404), not just
    // absent from the list.
    const nonA = (await serviceNames(page.request)).find((n) => !n.startsWith("a"));
    if (nonA) {
      const gated = await viewer.request.get(`/api/v1/services/${encodeURIComponent(nonA)}/traces?range=30d`);
      expect(gated.status()).toBe(404);
    }
  });

  test("NOT excludes a service the rest of the tree would grant", async ({ page, browser }) => {
    await requireEntitlement(page, "rbac_advanced");
    test.skip(aServices.length < 2, "need at least two 'a' services to prove exclusion");

    const excluded = aServices[0];
    const gid = await resetExprGroup(page.request);
    // (prefix "a") AND NOT (service equals <first a-service>)
    const policy = await page.request.post(`/api/v1/settings/groups/${gid}/policies`, {
      data: {
        kind: "expression",
        conditions: {
          op: "and",
          children: [
            { match: "prefix", value: "a" },
            { op: "not", children: [{ match: "equals", value: excluded }] },
          ],
        },
      },
    });
    expect(policy.ok()).toBeTruthy();
    await bindExprViewer(page.request, gid);

    const viewer = await (await browser.newContext()).newPage();
    await logIn(viewer, EXPR_VIEWER_EMAIL, EXPR_VIEWER_PASSWORD);
    const visible = (await serviceNames(viewer.request)).sort();
    expect(visible).toEqual(aServices.filter((n) => n !== excluded));
    expect(visible).not.toContain(excluded);
  });

  test("malformed expression is rejected at write (400)", async ({ page }) => {
    await requireEntitlement(page, "rbac_advanced");
    const gid = await resetExprGroup(page.request);
    const bad = await page.request.post(`/api/v1/settings/groups/${gid}/policies`, {
      data: { kind: "expression", conditions: { op: "not", children: [{ attr: "x", match: "regex", value: "(" }] } },
    });
    expect(bad.status()).toBe(400);
  });
});

// ── Scoped manage (RBAC v2 phase 2, EE) ────────────────────────────────
//
// The headline enterprise story: an ORG-VIEWER who is EDITOR in a group
// manages exactly the group's scope — edits in-scope services, creates
// integrations contained in the scope, and is denied everything else
// (out-of-scope matchers, class-A org config, org-wide dashboards).

test.describe("RBAC — scoped manage (EE)", () => {
  test.describe.configure({ mode: "serial" });

  const SM_EMAIL = "e2e-scoped-editor@sluicio.local";
  const SM_PASSWORD = "e2e-scoped-editor-pw1";
  const SM_GROUP = "e2e-scoped-manage";
  const SCOPED_SERVICE = "sluicio-otel-collector";

  async function setupScopedEditor(admin: APIRequestContext): Promise<void> {
    const list = await (await admin.get("/api/v1/settings/groups")).json();
    for (const g of list.groups ?? []) {
      if (g.slug === SM_GROUP) await admin.delete(`/api/v1/settings/groups/${g.id}`);
    }
    const created = await admin.post("/api/v1/settings/groups", {
      data: { slug: SM_GROUP, name: "E2E Scoped Manage" },
    });
    const gid = (await created.json()).id;
    const add = await admin.post("/api/v1/settings/members", {
      data: { email: SM_EMAIL, name: "E2E Scoped Editor", password: SM_PASSWORD, role: "viewer" },
    });
    if (!add.ok() && add.status() !== 409) throw new Error(`provision: ${add.status()}`);
    const members = await (await admin.get("/api/v1/settings/members")).json();
    const uid = (members.members ?? []).find(
      (m: { user: { email: string; id: string } }) => m.user.email === SM_EMAIL,
    )?.user.id;
    // EDITOR in the group — the capability axis.
    await admin.post(`/api/v1/settings/groups/${gid}/members`, { data: { user_id: uid, role: "editor" } });
    await admin.post(`/api/v1/settings/groups/${gid}/policies`, {
      data: { kind: "service", target_service_name: SCOPED_SERVICE },
    });
  }

  test.beforeEach(async ({ page }) => {
    await logIn(page); // admin
    await requireEntitlement(page, "rbac_advanced");
    await setupScopedEditor(page.request);
  });

  test("group-editor manages exactly the scoped service", async ({ browser }) => {
    const page = await (await browser.newContext()).newPage();
    await logIn(page, SM_EMAIL, SM_PASSWORD);
    const r = page.request;

    // /me/access mirrors the capability.
    const access = await (await r.get("/api/v1/me/access")).json();
    expect(access.write_anywhere).toBe(true);
    expect(access.manage_all).toBe(false);
    expect(access.managed_services).toContain(SCOPED_SERVICE);

    // In-scope service edit → 200.
    const edit = await r.put(`/api/v1/services/${SCOPED_SERVICE}/metadata`, {
      data: { description: "managed by e2e scoped editor" },
    });
    expect(edit.ok()).toBeTruthy();

    // Out-of-scope service edit → 404 (invisible, not merely forbidden).
    const foreign = await r.put(`/api/v1/services/file-mover/metadata`, {
      data: { description: "nope" },
    });
    expect(foreign.status()).toBe(404);

    // Integration creation contained in scope → 201; then delete it (also
    // allowed — all members in scope).
    const mk = await r.post("/api/v1/integrations", {
      data: {
        slug: "e2e-scoped-integ",
        name: "E2E Scoped Integ",
        matchers: [{ operator: "equals", value: SCOPED_SERVICE }],
      },
    });
    expect(mk.status()).toBe(201);
    const integ = (await mk.json()).integration;
    expect((await r.delete(`/api/v1/integrations/${integ.id}`)).ok()).toBeTruthy();

    // Out-of-scope matcher → 403 with the containment message.
    const bad = await r.post("/api/v1/integrations", {
      data: {
        slug: "e2e-scoped-bad",
        name: "E2E Scoped Bad",
        matchers: [{ operator: "equals", value: "file-mover" }],
      },
    });
    expect(bad.status()).toBe(403);

    // Class-A org config stays closed: tags + channels + org dashboards.
    expect((await r.post("/api/v1/tags", { data: { slug: "e2e-sm", name: "x" } })).status()).toBe(403);
    expect((await r.post("/api/v1/notification-channels", { data: { name: "x", kind: "email" } })).status()).toBe(403);
    expect((await r.post("/api/v1/dashboards", { data: { name: "org-wide-nope" } })).status()).toBe(403);

    // Team dashboard → allowed; canManage stamped; delete works.
    const groups = await (await r.get("/api/v1/me/access")).json();
    const gid = groups.editor_groups[0]?.id;
    expect(gid).toBeTruthy();
    const dash = await r.post("/api/v1/dashboards", { data: { name: "e2e team dash", groupId: gid } });
    expect(dash.status()).toBe(201);
    const dbody = await dash.json();
    expect(dbody.canManage).toBe(true);
    expect((await r.delete(`/api/v1/dashboards/${dbody.id}`)).status()).toBe(204);
  });
});

// ── Resource sharing (RBAC v2 phase 3, EE) ─────────────────────────────
//
// Viewer-only shares: the grantee sees the resource, can't mutate
// anything, gets a digest entry, and revocation removes access.
//
// "The resource" and not "the resource + services", which is what this
// said while shares expanded an integration to its member service names
// (#28, migration 0096). That expansion is the defect the whole issue is
// about: a service name cannot express "this flow and not its siblings",
// so sharing one flow on a shared runtime handed over every other flow
// on it. A share was the easier of the two paths into it, because any
// editor can make one without touching policies.

test.describe("RBAC — resource sharing (EE)", () => {
  test.describe.configure({ mode: "serial" });

  const SHARE_EMAIL = "e2e-share-viewer@sluicio.local";
  const SHARE_PASSWORD = "e2e-share-viewer-pw1";

  test.beforeEach(async ({ page }) => {
    await logIn(page); // admin
    await requireEntitlement(page, "rbac_advanced");
    const add = await page.request.post("/api/v1/settings/members", {
      data: { email: SHARE_EMAIL, name: "E2E Share Viewer", password: SHARE_PASSWORD, role: "viewer" },
    });
    if (!add.ok() && add.status() !== 409) throw new Error(`provision: ${add.status()}`);
  });

  let shareCleanup: (() => Promise<void>) | null = null;
  test.afterEach(async () => {
    if (shareCleanup) await shareCleanup();
    shareCleanup = null;
  });

  test("share → grantee sees the integration view-only; digest lists it; revoke removes it", async ({ page, browser }) => {
    const admin = page.request;
    const fixture = await makeIntegrationWithMember(admin, "share");
    test.skip(!fixture.id, "cell has no services to build an integration from");
    shareCleanup = fixture.cleanup;
    const target = { id: fixture.id };

    // Clean any prior share for idempotency, then share to the user.
    const existing = (await (await admin.get(`/api/v1/integrations/${target.id}/shares`)).json()).shares ?? [];
    for (const sh of existing) await admin.delete(`/api/v1/integrations/${target.id}/shares/${sh.id}`);
    const mk = await admin.post(`/api/v1/integrations/${target.id}/shares`, {
      data: { grantee_kind: "user", grantee_email: SHARE_EMAIL },
    });
    expect(mk.status()).toBe(201);

    const viewer = await (await browser.newContext()).newPage();
    await logIn(viewer, SHARE_EMAIL, SHARE_PASSWORD);
    const seen = (await (await viewer.request.get("/api/v1/integrations?range=30d")).json()).integrations ?? [];
    expect(seen.map((i: { id: string }) => i.id)).toContain(target.id);

    // View only: mutations and share management stay closed.
    expect((await viewer.request.put(`/api/v1/integrations/${target.id}`, { data: { name: "x", description: "" } })).status()).toBe(403);
    expect((await viewer.request.get(`/api/v1/integrations/${target.id}/shares`)).status()).toBe(403);

    // Digest carries the share.
    const digest = await (await viewer.request.get("/api/v1/digest")).json();
    const sharedIds = (digest.shared ?? []).map((s: { resource_id: string }) => s.resource_id);
    expect(sharedIds).toContain(target.id);

    // Audit trail exists.
    const audit = await (await admin.get("/api/v1/audit-log?action=share.created&limit=1")).json();
    expect(audit.entries.length).toBe(1);

    // Revoke → invisible again.
    const shares = (await (await admin.get(`/api/v1/integrations/${target.id}/shares`)).json()).shares ?? [];
    for (const sh of shares) {
      expect((await admin.delete(`/api/v1/integrations/${target.id}/shares/${sh.id}`)).status()).toBe(204);
    }
    const seenAfter = (await (await viewer.request.get("/api/v1/integrations?range=30d")).json()).integrations ?? [];
    expect(seenAfter.map((i: { id: string }) => i.id)).not.toContain(target.id);
  });

  test("sharing one integration does not share its siblings on the same service", async ({ page, browser }) => {
    const admin = page.request;
    // Two integrations built from the SAME service, which is the shape
    // that broke: on a Node-RED or Camel runtime every flow is carried
    // by one service, so a grant keyed on service names cannot separate
    // them however it is written.
    const shared = await makeIntegrationWithMember(admin, "share-a");
    test.skip(!shared.id, "cell has no services to build an integration from");
    const sibling = await makeIntegrationWithMember(admin, "share-b");
    shareCleanup = async () => {
      await shared.cleanup();
      await sibling.cleanup();
    };

    const mk = await admin.post(`/api/v1/integrations/${shared.id}/shares`, {
      data: { grantee_kind: "user", grantee_email: SHARE_EMAIL },
    });
    expect(mk.status()).toBe(201);

    const viewer = await (await browser.newContext()).newPage();
    await logIn(viewer, SHARE_EMAIL, SHARE_PASSWORD);
    const seen = ((await (await viewer.request.get("/api/v1/integrations?range=30d")).json()).integrations ?? [])
      .map((i: { id: string }) => i.id);
    expect(seen).toContain(shared.id);
    expect(seen).not.toContain(sibling.id);

    // Reading the sibling directly is the assertion that matters: a list
    // can be filtered for display while the detail endpoint stays open.
    expect((await viewer.request.get(`/api/v1/integrations/${sibling.id}`)).status()).toBe(404);

    // And the service underneath is not granted by sharing a flow on it.
    const svcs = (await (await viewer.request.get("/api/v1/services?range=30d")).json()).services ?? [];
    expect(svcs.length).toBe(0);

    // The navigation is a hint derived from the GATE, not from the raw
    // policy composition - shares never appear in the latter, so reading
    // it directly hid every entry from a reader whose only access is a
    // share, including the one thing they can actually open.
    const nav = await (await viewer.request.get("/api/v1/me/navigation")).json();
    expect(nav.integrations).toBe(true);
    expect(nav.messages).toBe(true);
    expect(nav.services).toBe(false);
    expect(nav.unrestricted).toBe(false);
    await viewer.context().close();
  });

  test("system share parity + duplicate rejected", async ({ page }) => {
    const admin = page.request;
    const systems = (await (await admin.get("/api/v1/systems")).json()).systems ?? [];
    const target = systems.find((s: { member_count?: number }) => (s.member_count ?? 0) > 0) ?? systems[0];
    test.skip(!target, "cell has no systems");

    const existing = (await (await admin.get(`/api/v1/systems/${target.id}/shares`)).json()).shares ?? [];
    for (const sh of existing) await admin.delete(`/api/v1/systems/${target.id}/shares/${sh.id}`);

    const mk = await admin.post(`/api/v1/systems/${target.id}/shares`, {
      data: { grantee_kind: "user", grantee_email: SHARE_EMAIL },
    });
    expect(mk.status()).toBe(201);
    const dup = await admin.post(`/api/v1/systems/${target.id}/shares`, {
      data: { grantee_kind: "user", grantee_email: SHARE_EMAIL },
    });
    expect(dup.status()).toBe(409);
    // Unknown email → 400, not a share.
    const bad = await admin.post(`/api/v1/systems/${target.id}/shares`, {
      data: { grantee_kind: "user", grantee_email: "nobody@nowhere.example" },
    });
    expect(bad.status()).toBe(400);
    // Cleanup.
    const shares = (await (await admin.get(`/api/v1/systems/${target.id}/shares`)).json()).shares ?? [];
    for (const sh of shares) await admin.delete(`/api/v1/systems/${target.id}/shares/${sh.id}`);
  });
});

// ── Per-signal visibility (RBAC v2 phase 4, EE) ────────────────────────
//
// A logs-only grant: the member sees the service (nav/union), gets logs
// data, but traces/metrics read as empty — and even with a group-editor
// role, a signal-narrowed policy grants zero manage.

test.describe("RBAC — per-signal visibility (EE)", () => {
  test.describe.configure({ mode: "serial" });

  const SIG_EMAIL = "e2e-signal-viewer@sluicio.local";
  const SIG_PASSWORD = "e2e-signal-viewer-pw1";
  const SIG_GROUP = "e2e-signal-scope";
  // Resolved in beforeEach: a catalog service that actually HAS logs on
  // this cell. Hardcoding a name here is a trap — a previous pin to
  // "sluicio-otel-collector" only passed on stacks that happened to
  // receive a local collector's self-telemetry.
  let SIG_SERVICE = "";

  test.beforeEach(async ({ page }) => {
    await logIn(page); // admin
    await requireEntitlement(page, "rbac_advanced");
    const admin = page.request;
    const logs = (await (await admin.get("/api/v1/logs?range=30d&limit=50")).json()).logs ?? [];
    SIG_SERVICE = (logs.find((l: { service_name?: string }) => l.service_name)?.service_name as string) ?? "";
    test.skip(!SIG_SERVICE, "cell has no logs — seed telemetry first");
    const list = await (await admin.get("/api/v1/settings/groups")).json();
    for (const g of list.groups ?? []) {
      if (g.slug === SIG_GROUP) await admin.delete(`/api/v1/settings/groups/${g.id}`);
    }
    const created = await admin.post("/api/v1/settings/groups", {
      data: { slug: SIG_GROUP, name: "E2E Signal Scope" },
    });
    const gid = (await created.json()).id;
    const add = await admin.post("/api/v1/settings/members", {
      data: { email: SIG_EMAIL, name: "E2E Signal Viewer", password: SIG_PASSWORD, role: "viewer" },
    });
    if (!add.ok() && add.status() !== 409) throw new Error(`provision: ${add.status()}`);
    const members = await (await admin.get("/api/v1/settings/members")).json();
    const uid = (members.members ?? []).find(
      (m: { user: { email: string; id: string } }) => m.user.email === SIG_EMAIL,
    )?.user.id;
    // EDITOR in the group — proves signal-narrowed policies never manage.
    await admin.post(`/api/v1/settings/groups/${gid}/members`, { data: { user_id: uid, role: "editor" } });
    const pol = await admin.post(`/api/v1/settings/groups/${gid}/policies`, {
      data: { kind: "service", target_service_name: SIG_SERVICE, signals: ["logs"] },
    });
    expect(pol.ok()).toBeTruthy();
  });

  test("logs-only grant: service visible, logs flow, traces/metrics empty, zero manage", async ({ browser }) => {
    const page = await (await browser.newContext()).newPage();
    await logIn(page, SIG_EMAIL, SIG_PASSWORD);
    const r = page.request;

    // Union/nav: the service is listed and its detail declares logs-only.
    const services = (await (await r.get("/api/v1/services?range=30d")).json()).services ?? [];
    expect(services.map((s: { service_name: string }) => s.service_name)).toContain(SIG_SERVICE);
    const detail = await (await r.get(`/api/v1/services/${SIG_SERVICE}?range=30d`)).json();
    expect(detail.visible_signals).toEqual(["logs"]);

    // Logs endpoint: normal response. Traces/metrics: empty payloads.
    expect((await r.get(`/api/v1/services/${SIG_SERVICE}/logs?range=30d`)).ok()).toBeTruthy();
    const traces = await (await r.get(`/api/v1/services/${SIG_SERVICE}/traces?range=30d`)).json();
    expect(traces.traces ?? []).toHaveLength(0);
    const metrics = await (await r.get(`/api/v1/services/${SIG_SERVICE}/metric-names?range=30d`)).json();
    expect(metrics.metrics ?? []).toHaveLength(0);

    // Signal narrowing kills manage even for a group-editor.
    const access = await (await r.get("/api/v1/me/access")).json();
    expect(access.managed_services ?? []).not.toContain(SIG_SERVICE);
    const edit = await r.put(`/api/v1/services/${SIG_SERVICE}/metadata`, { data: { description: "nope" } });
    expect(edit.status()).toBe(403);
  });

  test("unknown signal rejected at policy write", async ({ page }) => {
    const admin = page.request;
    const list = await (await admin.get("/api/v1/settings/groups")).json();
    const gid = (list.groups ?? []).find((g: { slug: string }) => g.slug === SIG_GROUP)?.id;
    const bad = await admin.post(`/api/v1/settings/groups/${gid}/policies`, {
      data: { kind: "service", target_service_name: SIG_SERVICE, signals: ["spans"] },
    });
    expect(bad.status()).toBe(400);
  });
});

// ── Neighbor visibility (RBAC) ─────────────────────────────────────
//
// The dependency graph must not leak invisible services: a viewer
// scoped to one service sees an EMPTY adjacency list for it when all
// its neighbors are out of scope — names and traffic counts of
// unshared services read as nonexistent.

test.describe("RBAC — dependency graph hides invisible neighbors", () => {
  const NB_EMAIL = "e2e-nb-viewer@sluicio.local";
  const NB_PASSWORD = "e2e-nb-viewer-pw1";
  const NB_SERVICE = "analytics-processor"; // seeded with a kafka-bridge upstream

  test("scoped viewer sees no out-of-scope neighbors", async ({ page, browser }) => {
    await logIn(page); // admin
    const admin = page.request;
    await requireEntitlement(admin, "rbac_advanced");

    // Baseline: the admin must see at least one neighbor, or the
    // assertion below would pass vacuously.
    const full = await (await admin.get(`/api/v1/services/${NB_SERVICE}/neighbors?range=1h`)).json();
    const fullCount = (full.upstream ?? []).length + (full.downstream ?? []).length;
    test.skip(fullCount === 0, `${NB_SERVICE} has no neighbors in this window — seed traces first`);

    // Provision (idempotent): viewer + group + service policy on
    // NB_SERVICE only.
    const add = await admin.post("/api/v1/settings/members", {
      data: { email: NB_EMAIL, name: "E2E NB Viewer", password: NB_PASSWORD, role: "viewer" },
    });
    if (!add.ok() && add.status() !== 409) throw new Error(`provision: ${add.status()}`);
    let gid: string;
    const mk = await admin.post("/api/v1/settings/groups", { data: { name: "E2E NB Scope", slug: "e2e-nb-scope" } });
    if (mk.ok()) {
      gid = (await mk.json()).id;
    } else {
      const groups = (await (await admin.get("/api/v1/settings/groups")).json()).groups ?? [];
      gid = groups.find((g: { slug: string }) => g.slug === "e2e-nb-scope").id;
    }
    const members = (await (await admin.get("/api/v1/settings/members")).json()).members ?? [];
    const uid = members.find((m: { user: { email: string } }) => m.user.email === NB_EMAIL).user.id;
    await admin.post(`/api/v1/settings/groups/${gid}/members`, { data: { user_id: uid, role: "viewer" } });
    // Idempotent: the policies API happily stores exact duplicates (the
    // resolver unions, so it's harmless there) — but stacking one per
    // run litters the org, so only add when absent.
    const existing = (await (await admin.get(`/api/v1/settings/groups/${gid}/policies`)).json()).policies ?? [];
    const already = existing.some(
      (p: { kind: string; target_service_name?: string }) => p.kind === "service" && p.target_service_name === NB_SERVICE,
    );
    if (!already) {
      const pol = await admin.post(`/api/v1/settings/groups/${gid}/policies`, {
        data: { kind: "service", target_service_name: NB_SERVICE },
      });
      if (!pol.ok() && pol.status() !== 409) throw new Error(`policy: ${pol.status()}`);
    }

    const viewer = await (await browser.newContext()).newPage();
    await logIn(viewer, NB_EMAIL, NB_PASSWORD);
    const res = await viewer.request.get(`/api/v1/services/${NB_SERVICE}/neighbors?range=1h`);
    expect(res.status()).toBe(200); // the focal service itself is in scope
    const scoped = await res.json();
    // kafka-bridge (and anything else) is out of scope → filtered out.
    expect(scoped.upstream ?? []).toHaveLength(0);
    expect(scoped.downstream ?? []).toHaveLength(0);
  });
});

// ── Org-editor ceiling ──────────────────────────────────────────────────
//
// An org-wide editor mutates monitoring resources but never org
// administration: members, groups, and cell-wide settings stay closed.
test.describe("RBAC — org editor ceiling", () => {
  const ED_EMAIL = "e2e-rbac-editor@sluicio.local";
  const ED_PASSWORD = "e2e-rbac-editor-pw1";

  test("editor mutates resources, never org administration", async ({ page, browser }) => {
    await logIn(page); // admin provisions the editor
    const add = await page.request.post("/api/v1/settings/members", {
      data: { email: ED_EMAIL, name: "E2E RBAC Editor", password: ED_PASSWORD, role: "editor" },
    });
    if (!add.ok() && add.status() !== 409) throw new Error(`provision: ${add.status()}`);

    const ed = await (await browser.newContext()).newPage();
    await logIn(ed, ED_EMAIL, ED_PASSWORD);
    const r = ed.request;

    // CAN: create and delete an integration.
    const mk = await r.post("/api/v1/integrations", {
      data: { slug: `e2e-editor-integ-${Date.now()}`, name: "E2E Editor Integ", matchers: [] },
    });
    expect(mk.status()).toBe(201);
    const integID = (await mk.json()).integration?.id ?? (await mk.json()).id;
    expect((await r.delete(`/api/v1/integrations/${integID}`)).ok()).toBeTruthy();

    // CANNOT: member administration (read is recon-sensitive too).
    expect((await r.get("/api/v1/settings/members")).status()).toBe(403);
    expect(
      (
        await r.post("/api/v1/settings/members", {
          data: { email: "nope@x.se", name: "n", password: "npw12345", role: "viewer" },
        })
      ).status(),
    ).toBe(403);

    // CANNOT: group administration.
    expect(
      (await r.post("/api/v1/settings/groups", { data: { slug: "e2e-ed-grp", name: "x" } })).status(),
    ).toBe(403);

    // CANNOT: cell-wide settings (operator surface).
    expect(
      (await r.patch("/api/v1/cell-settings/system", { data: { environment: "hacked" } })).status(),
    ).toBe(403);

    await ed.context().close();
  });
});

// ── Operator vs org-admin split ─────────────────────────────────────────
//
// A second ADMIN member is not a cell operator: org administration works,
// cell-wide settings refuse. On single-org installs the bootstrap admin
// is the operator, which hides this boundary — this pins it.
test.describe("RBAC — non-operator admin", () => {
  const AD_EMAIL = "e2e-rbac-admin2@sluicio.local";
  const AD_PASSWORD = "e2e-rbac-admin2-pw1";

  test("org admin without operator cannot touch cell-wide settings", async ({ page, browser }) => {
    await logIn(page);
    const add = await page.request.post("/api/v1/settings/members", {
      data: { email: AD_EMAIL, name: "E2E Admin Two", password: AD_PASSWORD, role: "admin" },
    });
    if (!add.ok() && add.status() !== 409) throw new Error(`provision: ${add.status()}`);

    const ad = await (await browser.newContext()).newPage();
    await logIn(ad, AD_EMAIL, AD_PASSWORD);
    const r = ad.request;

    // CAN: org administration (member list).
    expect((await r.get("/api/v1/settings/members")).ok()).toBeTruthy();

    // CANNOT: cell-wide system settings — operator-gated server-side.
    expect(
      (await r.patch("/api/v1/cell-settings/system", { data: { environment: "prod2" } })).status(),
    ).toBe(403);

    await ad.context().close();
  });
});

// ── Per-signal combinations beyond logs-only ────────────────────────────
test.describe("RBAC — per-signal combinations (EE)", () => {
  test.describe.configure({ mode: "serial" });

  const MX_PASSWORD = "e2e-metrics-viewer-pw1";
  // Discovered per run: a service that emits metrics AND messages
  // (seeded cells differ in which services carry which signals).
  //
  // Both signals, not just metrics. Each test here grants ONE signal and
  // asserts the others come back empty — which only proves anything if
  // the service actually has the others to withhold. Picking on metrics
  // alone also made the messages-only test assert >0 messages on a
  // service that had none, which is a fixture mismatch, not a finding.
  let MX_SERVICE = "";

  test.beforeEach(async ({ page }) => {
    await logIn(page);
    await requireEntitlement(page, "rbac_advanced");
    const svcs = (await (await page.request.get("/api/v1/services?range=24h")).json()).services ?? [];
    MX_SERVICE = "";
    for (const s of svcs.slice(0, 10)) {
      const cat = await (
        await page.request.get(`/api/v1/metric-catalog?range=24h&service=${encodeURIComponent(s.service_name)}`)
      ).json();
      if ((cat.metrics ?? []).length === 0) continue;
      const msgs = await (
        await page.request.post("/api/v1/messages/search?range=24h", {
          data: { filters: [{ field: "service", op: "is", value: s.service_name }], limit: 1 },
        })
      ).json();
      if ((msgs.results ?? []).length > 0) {
        MX_SERVICE = s.service_name;
        break;
      }
    }
    test.skip(!MX_SERVICE, "cell has no service carrying both metrics and messages");
  });

  // Distinct identity per combination — the resolver memoizes per-signal
  // materializations per user, so reusing one user across combinations
  // serves the previous grant from cache.
  async function provisionSignalViewer(admin: APIRequestContext, tag: string, signals: string[]) {
    const email = `e2e-${tag}-viewer@sluicio.local`;
    const slug = `e2e-${tag}-scope`;
    const list = await (await admin.get("/api/v1/settings/groups")).json();
    for (const g of list.groups ?? []) {
      if (g.slug === slug) await admin.delete(`/api/v1/settings/groups/${g.id}`);
    }
    const gid = (await (await admin.post("/api/v1/settings/groups", { data: { slug, name: `E2E ${tag} scope` } })).json()).id;
    const add = await admin.post("/api/v1/settings/members", {
      data: { email, name: `E2E ${tag} viewer`, password: MX_PASSWORD, role: "viewer" },
    });
    if (!add.ok() && add.status() !== 409) throw new Error(`provision: ${add.status()}`);
    const members = await (await admin.get("/api/v1/settings/members")).json();
    const uid = (members.members ?? []).find(
      (m: { user: { email: string; id: string } }) => m.user.email === email,
    )?.user.id;
    await admin.post(`/api/v1/settings/groups/${gid}/members`, { data: { user_id: uid, role: "viewer" } });
    const pol = await admin.post(`/api/v1/settings/groups/${gid}/policies`, {
      data: { kind: "service", target_service_name: MX_SERVICE, signals },
    });
    expect(pol.ok()).toBeTruthy();
    return email;
  }

  test("metrics-only grant: metrics flow, logs and messages stay empty", async ({ page, browser }) => {
    const email = await provisionSignalViewer(page.request, "metricsonly", ["metrics"]);
    const v = await (await browser.newContext()).newPage();
    await logIn(v, email, MX_PASSWORD);
    const r = v.request;

    const metrics = await (await r.get(`/api/v1/metric-catalog?range=24h&service=${MX_SERVICE}`)).json();
    expect((metrics.metrics ?? []).length).toBeGreaterThan(0);

    const logs = await (await r.get(`/api/v1/logs?range=24h&service=${MX_SERVICE}&limit=10`)).json();
    expect(logs.logs ?? []).toHaveLength(0);

    const msgs = await (
      await r.post("/api/v1/messages/search?range=24h", {
        data: { filters: [{ field: "service", op: "is", value: MX_SERVICE }], limit: 10 },
      })
    ).json();
    expect(msgs.results ?? []).toHaveLength(0);
    await v.context().close();
  });

  test("messages-only grant: the business lens works, raw signals stay empty", async ({ page, browser }) => {
    const email = await provisionSignalViewer(page.request, "messagesonly", ["messages"]);
    const v = await (await browser.newContext()).newPage();
    await logIn(v, email, MX_PASSWORD);
    const r = v.request;

    const msgs = await (
      await r.post("/api/v1/messages/search?range=24h", {
        data: { filters: [{ field: "service", op: "is", value: MX_SERVICE }], limit: 10 },
      })
    ).json();
    expect((msgs.results ?? []).length).toBeGreaterThan(0);

    const logs = await (await r.get(`/api/v1/logs?range=24h&service=${MX_SERVICE}&limit=10`)).json();
    expect(logs.logs ?? []).toHaveLength(0);
    const metrics = await (await r.get(`/api/v1/metric-catalog?range=24h&service=${MX_SERVICE}`)).json();
    expect(metrics.metrics ?? []).toHaveLength(0);
    await v.context().close();
  });
});

// ── Sharing rejects non-members (no pending shares by design) ───────────
test.describe("RBAC — share grantee must be an org member (EE)", () => {
  test("sharing to an unknown email is rejected", async ({ page }) => {
    await logIn(page);
    await requireEntitlement(page, "rbac_advanced");
    const integs = stableIntegrations(
      (await (await page.request.get("/api/v1/integrations?range=30d")).json()).integrations ?? [],
    );
    test.skip(integs.length === 0, "cell has no integrations");
    const res = await page.request.post(`/api/v1/integrations/${integs[0].id}/shares`, {
      data: { grantee_kind: "user", grantee_email: "ghost-never-existed@e2e.local" },
    });
    expect(res.ok()).toBeFalsy();
    expect((await res.text())).toContain("no such user");
  });
});

// ── Service-account scoping: SAs are group members ──────────────────────
// docs/service-account-scoping-design.md — the resolution of issue #2.
// Scoped (the default) means deny-by-default with visibility resolved
// from group memberships exactly like a user's; org_wide is the
// explicit, audited opt-in to the old org-wide read.
test.describe("RBAC — service-account scoping", () => {
  // Serial on purpose: the forbid test flips a CELL-WIDE knob
  // (rbac.forbid_org_wide_service_accounts) that would 403 the sibling
  // org-wide test if they ran on parallel workers.
  test.describe.configure({ mode: "serial" });

  test("scoped viewer SA: deny-by-default, group membership grants exactly its scope; writes refused", async ({ page, request }) => {
    await logIn(page);
    const admin = page.request;
    const stamp = Date.now().toString(36);

    // Pick a real service for the group's grant.
    const catalog = await (await admin.get("/api/v1/services?range=24h")).json();
    const svc = (catalog.services ?? [])[0]?.service_name as string | undefined;
    expect(svc).toBeTruthy();

    const sa = await (
      await admin.post("/api/v1/settings/service-accounts", {
        data: { name: `e2e-sa-scoped-${stamp}`, description: "rbac scoping test", role: "viewer" },
      })
    ).json();
    const saID = sa.id;
    expect(sa.scope).toBe("scoped"); // least privilege is the default
    const minted = await (
      await admin.post(`/api/v1/settings/service-accounts/${saID}/tokens`, { data: { name: "t1" } })
    ).json();
    const token = minted.plaintext; // secret returned exactly once
    expect(token).toBeTruthy();
    const auth = { Authorization: `Bearer ${token}` };

    let integID = "";
    let gid = "";
    try {
      // Group-less scoped SA sees NOTHING — same deny-by-default as a
      // group-less viewer user.
      const before = await (await request.get("/api/v1/services?range=24h", { headers: auth })).json();
      expect((before.services ?? []).length).toBe(0);

      // Grant via the group machinery (CE attach): integration matching
      // one service, group attached, SA joins the group as viewer.
      const mk = await admin.post("/api/v1/integrations", {
        data: { slug: `e2e-sa-integ-${stamp}`, name: "E2E SA Integ", matchers: [{ operator: "equals", value: svc }] },
      });
      integID = (await mk.json()).integration.id;
      gid = (
        await (
          await admin.post("/api/v1/settings/groups", {
            data: { slug: `e2e-sa-group-${stamp}`, name: "E2E SA Group" },
          })
        ).json()
      ).id;
      expect((await admin.put(`/api/v1/integrations/${integID}/groups`, { data: { group_ids: [gid] } })).ok()).toBeTruthy();
      expect(
        (
          await admin.post(`/api/v1/settings/groups/${gid}/members`, {
            data: { service_account_id: saID, role: "viewer" },
          })
        ).ok(),
      ).toBeTruthy();

      // Now the SA sees exactly the granted service — nothing else.
      const after = await (await request.get("/api/v1/services?range=24h", { headers: auth })).json();
      const names = (after.services ?? []).map((s: { service_name: string }) => s.service_name);
      expect(names).toEqual([svc]);

      // Role gates still hold: writes and org administration refused.
      expect(
        (
          await request.post("/api/v1/integrations", {
            headers: auth,
            data: { slug: "e2e-sa-nope", name: "nope", matchers: [] },
          })
        ).status(),
      ).toBe(403);
      expect((await request.get("/api/v1/settings/members", { headers: auth })).status()).toBe(403);
    } finally {
      if (integID) await admin.delete(`/api/v1/integrations/${integID}`);
      if (gid) await admin.delete(`/api/v1/settings/groups/${gid}`);
      await admin.delete(`/api/v1/settings/service-accounts/${saID}`);
    }
  });

  test("org-wide SA is an explicit opt-in and reads the whole org", async ({ page, request }) => {
    await logIn(page);
    const admin = page.request;
    const adminCount = ((await (await admin.get("/api/v1/services?range=24h")).json()).services ?? []).length;
    expect(adminCount).toBeGreaterThan(0);

    const sa = await (
      await admin.post("/api/v1/settings/service-accounts", {
        data: { name: `e2e-sa-orgwide-${Date.now().toString(36)}`, role: "viewer", scope: "org_wide" },
      })
    ).json();
    try {
      expect(sa.scope).toBe("org_wide");
      const token = (
        await (await admin.post(`/api/v1/settings/service-accounts/${sa.id}/tokens`, { data: { name: "t1" } })).json()
      ).plaintext;
      const view = await (
        await request.get("/api/v1/services?range=24h", { headers: { Authorization: `Bearer ${token}` } })
      ).json();
      expect((view.services ?? []).length).toBe(adminCount);
    } finally {
      await admin.delete(`/api/v1/settings/service-accounts/${sa.id}`);
    }
  });

  test("settings UI: scope badge, Access panel, and the group picker's labelled SA section", async ({ page }) => {
    await logIn(page);
    const admin = page.request;
    const stamp2 = Date.now().toString(36);
    const saName = `e2e-sa-ui-${stamp2}`;
    const groupName = `E2E SA UI Group ${stamp2}`;
    const sa = await (
      await admin.post("/api/v1/settings/service-accounts", { data: { name: saName, role: "viewer" } })
    ).json();
    const gid = (
      await (
        await admin.post("/api/v1/settings/groups", { data: { slug: `e2e-sa-ui-${stamp2}`, name: groupName } })
      ).json()
    ).id;

    try {
      // SA list: the scoped badge is on the row; the Access panel lists
      // the (empty) memberships and offers the org-wide switch.
      await page.goto("/settings?tab=service-accounts");
      const row = page.locator("div").filter({ hasText: saName }).last();
      await expect(page.getByText(saName)).toBeVisible();
      await expect(row.getByText("scoped", { exact: true })).toBeVisible();
      await row.getByRole("button", { name: "Access" }).click();
      await expect(page.getByText("this account currently sees nothing")).toBeVisible();
      // Join the group from the Access panel.
      await page.getByRole("combobox").filter({ hasText: "Add to team…" }).selectOption({ label: groupName });
      await page.getByRole("button", { name: "Add", exact: true }).click();
      await expect(page.getByText(groupName).first()).toBeVisible();

      // Group blade: the SA member renders with the machine marker, and
      // the Add-member picker labels service accounts distinctly.
      await page.goto("/settings?tab=groups");
      await page.getByRole("row", { name: new RegExp(groupName) }).click();
      // exact:true — the member cell's accessible name is the bare SA
      // name; the badge variant ("… service account") must not create a
      // strict-mode ambiguity (it did on CI).
      await expect(page.getByRole("cell", { name: saName, exact: true }).first()).toBeVisible();
      await expect(page.getByText("service account", { exact: true }).first()).toBeVisible();
    } finally {
      await admin.delete(`/api/v1/settings/groups/${gid}`);
      await admin.delete(`/api/v1/settings/service-accounts/${sa.id}`);
    }
  });

  test("forbid-org-wide cell setting rejects the opt-in and downgrades existing org-wide SAs", async ({ page, request }) => {
    await logIn(page);
    const admin = page.request;

    // An org-wide SA created BEFORE the prohibition…
    const sa = await (
      await admin.post("/api/v1/settings/service-accounts", {
        data: { name: `e2e-sa-forbid-${Date.now().toString(36)}`, role: "viewer", scope: "org_wide" },
      })
    ).json();
    const token = (
      await (await admin.post(`/api/v1/settings/service-accounts/${sa.id}/tokens`, { data: { name: "t1" } })).json()
    ).plaintext;
    const auth = { Authorization: `Bearer ${token}` };

    try {
      expect(
        (
          await admin.patch("/api/v1/cell-settings/system", { data: { forbid_org_wide_service_accounts: true } })
        ).ok(),
      ).toBeTruthy();

      // …creating a new org-wide SA is refused…
      expect(
        (
          await admin.post("/api/v1/settings/service-accounts", {
            data: { name: `e2e-sa-forbid2-${Date.now().toString(36)}`, role: "viewer", scope: "org_wide" },
          })
        ).status(),
      ).toBe(403);

      // …and the pre-existing org-wide SA resolves as scoped (group-less
      // → nothing) while the prohibition is on. Defense in depth.
      const view = await (await request.get("/api/v1/services?range=24h", { headers: auth })).json();
      expect((view.services ?? []).length).toBe(0);
    } finally {
      await admin.patch("/api/v1/cell-settings/system", { data: { forbid_org_wide_service_accounts: false } });
      await admin.delete(`/api/v1/settings/service-accounts/${sa.id}`);
    }
  });
});

// ── MCP inherits the caller token's RBAC ────────────────────────────────
test.describe("RBAC — MCP surface", () => {
  async function mcpListServices(request: APIRequestContext, token: string) {
    const resp = await request.post("/api/v1/mcp", {
      headers: { Authorization: `Bearer ${token}` },
      data: {
        jsonrpc: "2.0",
        id: 1,
        method: "tools/call",
        params: { name: "sluicio_list_services", arguments: { window: "24h" } },
      },
    });
    expect(resp.ok()).toBeTruthy();
    const body = await resp.json();
    expect(body.result?.isError).toBeFalsy();
    return JSON.parse(body.result.content[0].text);
  }

  test("admin token sees services; scoped viewer token sees none", async ({ page, request }) => {
    await logIn(page);
    const admin = page.request;
    // Admin PAT.
    const adminTok = (await (await admin.post("/api/v1/settings/tokens", { data: { name: `e2e-mcp-admin-${Date.now()}` } })).json()).plaintext;
    const adminView = await mcpListServices(request, adminTok);
    expect((adminView.services ?? []).length).toBeGreaterThan(0);

    // Group-less viewer service-account token → MCP shows nothing.
    const sa = await (
      await admin.post("/api/v1/settings/service-accounts", {
        data: { name: `e2e-sa-mcp-${Date.now()}`, description: "mcp rbac", role: "viewer" },
      })
    ).json();
    const saID = sa.id ?? sa.account?.id;
    const minted = await (
      await admin.post(`/api/v1/settings/service-accounts/${saID}/tokens`, { data: { name: "t1" } })
    ).json();
    const viewerTok = minted.plaintext;
    // MCP must mirror REST exactly for the same token (loopback dispatch).
    // A group-less SCOPED viewer SA is deny-by-default — an AI assistant
    // holding this token sees nothing until the SA joins a group
    // (docs/service-account-scoping-design.md).
    const viewerView = await mcpListServices(request, viewerTok);
    const restView = await (
      await request.get("/api/v1/services?range=24h", { headers: { Authorization: `Bearer ${viewerTok}` } })
    ).json();
    expect((viewerView.services ?? []).length).toBe(0);
    expect((viewerView.services ?? []).length).toBe((restView.services ?? []).length);

    await admin.delete(`/api/v1/settings/service-accounts/${saID}`);
  });

  test("usage report tool: admin token gets the report, viewer token is refused", async ({ page, request }) => {
    await logIn(page);
    const admin = page.request;
    const callUsage = async (token: string) => {
      const resp = await request.post("/api/v1/mcp", {
        headers: { Authorization: `Bearer ${token}` },
        data: {
          jsonrpc: "2.0",
          id: 1,
          method: "tools/call",
          params: { name: "sluicio_usage_report", arguments: { window: "7d" } },
        },
      });
      expect(resp.ok()).toBeTruthy();
      return (await resp.json()).result;
    };

    const adminTok = (await (await admin.post("/api/v1/settings/tokens", { data: { name: `e2e-mcp-usage-${Date.now()}` } })).json()).plaintext;
    const ok = await callUsage(adminTok);
    expect(ok.isError).toBeFalsy();
    const report = JSON.parse(ok.content[0].text);
    for (const signal of ["metrics", "logs", "traces"]) {
      expect(report[signal], signal).toBeTruthy();
      expect(typeof report[signal].unused).toBe("number");
    }

    // The endpoint is admin-gated — a viewer service-account token gets a
    // tool error (the REST 403 surfaces through MCP), never a report.
    const sa = await (
      await admin.post("/api/v1/settings/service-accounts", {
        data: { name: `e2e-sa-usage-${Date.now()}`, description: "mcp usage rbac", role: "viewer" },
      })
    ).json();
    const saID = sa.id ?? sa.account?.id;
    const viewerTok = (
      await (await admin.post(`/api/v1/settings/service-accounts/${saID}/tokens`, { data: { name: "t1" } })).json()
    ).plaintext;
    const denied = await callUsage(viewerTok);
    expect(denied.isError).toBeTruthy();

    await admin.delete(`/api/v1/settings/service-accounts/${saID}`);
  });
});

// ── Attach before telemetry ─────────────────────────────────────────────
//
// Visibility used to flow through MEMBER SERVICES, so a group attached
// to an integration that had no telemetry yet was granted nothing: you
// set up access ahead of the data, and it silently did nothing until
// spans arrived. The previous version of this test pinned that as
// "current semantics" and said to flip it if the product decided direct
// attachment should reveal the row. Issue #28 decided exactly that.
//
// Integrations are now granted as themselves, so the attachment works
// immediately and the row is visible while still empty. The service
// stays invisible — attaching an integration is not a grant of the
// services under it, which is what kept every sibling integration on a
// shared runtime reachable.
test.describe("RBAC — attach before telemetry", () => {
  // A viewer of its own. It used to borrow the shared viewer, whose
  // account five other tests provision at the same moment; while users
  // were not unique by email (0119) that race minted twins, the team
  // landed on one and sign-in found another, and the list came back
  // empty. The server no longer allows twins, and this test no longer
  // shares an account with anything that runs beside it.
  const PRETEL_EMAIL = "e2e-pretel-viewer@sluicio.local";
  const PRETEL_PASSWORD = "e2e-pretel-viewer-pw1";

  test("group attached to a service-less integration sees that integration", async ({ page, browser }) => {
    await logIn(page);
    const admin = page.request;
    const stamp = Date.now().toString(36);
    const add = await admin.post("/api/v1/settings/members", {
      data: { email: PRETEL_EMAIL, name: "E2E PreTel Viewer", password: PRETEL_PASSWORD, role: "viewer" },
    });
    if (!add.ok() && add.status() !== 409) throw new Error(`provision pretel viewer: ${add.status()}`);
    const members = await (await admin.get("/api/v1/settings/members")).json();
    const uid = (members.members ?? []).find(
      (m: { user: { email: string; id: string } }) => m.user.email === PRETEL_EMAIL,
    )?.user.id;
    expect(uid, "pretel viewer user id").toBeTruthy();

    const grp = await admin.post("/api/v1/settings/groups", {
      data: { slug: `e2e-pretel-${stamp}`, name: "E2E PreTelemetry" },
    });
    expect(grp.ok()).toBeTruthy();
    const gid = (await grp.json()).id;
    const mk = await admin.post("/api/v1/integrations", {
      data: { slug: `e2e-pretel-integ-${stamp}`, name: "E2E PreTel Integ", matchers: [] },
    });
    expect(mk.ok()).toBeTruthy();
    const integID = (await mk.json()).integration.id as string;

    try {
      expect(
        (await admin.post(`/api/v1/settings/groups/${gid}/members`, { data: { user_id: uid, role: "viewer" } })).ok(),
      ).toBeTruthy();
      expect((await admin.put(`/api/v1/integrations/${integID}/groups`, { data: { group_ids: [gid] } })).ok()).toBeTruthy();

      const viewer = await (await browser.newContext()).newPage();
      await logIn(viewer, PRETEL_EMAIL, PRETEL_PASSWORD);
      const list = await viewer.request.get("/api/v1/integrations?range=30d");
      expect(list.ok()).toBeTruthy();
      const seen = (await list.json()).integrations ?? [];
      expect(seen.map((i: { id: string }) => i.id)).toContain(integID);

      // Granted the integration, not the services beneath it. With no
      // telemetry there are none yet, so the assertion that carries weight
      // is that the grant did not become a service grant on the way in.
      const svcs = await viewer.request.get("/api/v1/services?range=30d");
      expect(svcs.ok()).toBeTruthy();
      expect((await svcs.json()).services ?? []).toHaveLength(0);
      await viewer.context().close();
    } finally {
      // The team goes with the test, so a later run's viewer is in no
      // team but its own.
      await admin.delete(`/api/v1/integrations/${integID}`);
      await admin.delete(`/api/v1/settings/groups/${gid}`);
    }
  });
});
