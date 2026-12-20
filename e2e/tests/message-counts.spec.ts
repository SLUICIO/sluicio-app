// SPDX-License-Identifier: Apache-2.0
//
// The number of messages is what everything else on the dashboard is read
// against, so it is checked against the truth: traffic whose every message
// is known here, counted by hand, next to what each integration's card, its
// page, its traffic graph, its message list read to the end and the
// dashboard's total say. Over every range
// the app offers, over chosen periods that ended earlier, and again after
// telemetry arrived hours and days late.
import { randomBytes } from "node:crypto";
import { test, expect, type APIRequestContext } from "@playwright/test";
import { logIn } from "./fixtures";
import { encodeTraceExport } from "./otlp";

const INGEST = process.env.E2E_INGEST_URL || "http://localhost:4318";
const MIN = 60_000;
const HOUR = 60 * MIN;

interface Span {
  svc: string;
  name: string;
  flow?: string;
  error: boolean;
  atMs: number;
  traceId: string;
  spanId: string;
  parentSpanId?: string;
}

test("every integration's count, and the dashboard's total, is what was sent", async ({ page, request }) => {
  test.setTimeout(300_000);
  const run = Date.now().toString(36);
  const svc = (n: string) => `e2e-count-${n}-${run}`;
  const [shop, erp, bank, rt] = ["shop", "erp", "bank", "rt"].map(svc);
  const sent: Span[] = [];

  // One message: a chain of spans, gap apart, some of them failed.
  const message = (atMs: number, steps: [svc: string, flow?: string][], failed: number[] = [], gap = 200) => {
    const traceId = randomBytes(16).toString("hex");
    const spans: Span[] = [];
    steps.forEach(([s, flow], i) =>
      spans.push({
        svc: s,
        flow,
        name: `step ${i}`,
        error: failed.includes(i),
        atMs: atMs + i * gap,
        traceId,
        spanId: randomBytes(8).toString("hex"),
        parentSpanId: spans[i - 1]?.spanId,
      }),
    );
    return spans;
  };
  const send = async (spans: Span[]) => {
    for (const s of new Set(spans.map((x) => x.svc))) {
      const resp = await request.post(`${INGEST}/v1/traces`, {
        headers: { "Content-Type": "application/x-protobuf" },
        data: encodeTraceExport(
          s,
          spans.filter((x) => x.svc === s).map((x) => ({ ...x, attrs: x.flow ? { flow: x.flow } : undefined })),
        ),
      });
      expect(resp.ok(), `ingest: ${resp.status()}`).toBeTruthy();
    }
    sent.push(...spans);
  };

  // Every group sits 20 s into a minute and 25 minutes or more from the
  // edge of any range below, which start at the minute or the hour.
  const start = Math.floor(Date.now() / MIN) * MIN + 20_000;
  const hour = Math.floor(Date.now() / HOUR) * HOUR;
  const batch = (at: number) => [
    ...message(at, [[shop], [erp], [bank]]),
    ...message(at, [[shop], [erp]], [0, 1]), // failed twice, one message
    ...message(at, [[erp], [bank]], [1]),
    ...message(at, [[rt, "A"], [rt]], [1]), // fails below the span that says A
    ...message(at, [[rt, "B"], [rt]]),
    ...message(at, [[rt, "A"], [rt, "B"]]),
  ];
  await send([
    ...batch(start - 4 * MIN),
    ...batch(start - 7 * MIN),
    ...[3, 20, 30, 50, 75, 130].flatMap((h) => batch(hour - h * HOUR + 30 * MIN + 20_000)),
    // A message that takes forty minutes, across an hour.
    ...message(hour - 10 * HOUR - 15 * MIN, [[shop], [bank]], [0], 40 * MIN),
  ]);

  await logIn(page);
  const api = page.request;
  const member = (value: string, match_group: number) => ({ attribute: "service.name", operator: "equals", value, match_group, member: match_group });
  const flow = (value: string, include_descendants: boolean) => [
    { ...member(rt, 0), include_descendants },
    { attribute: "flow", operator: "equals", value, match_group: 0, member: 0, include_descendants },
  ];
  const of = (...names: string[]) => (t: Span[]) => t.filter((s) => names.includes(s.svc));
  // What each selects, said a second time in the plainest words.
  const integrations = [
    { name: "orders", body: { matchers: [member(shop, 0), member(erp, 1)] }, select: of(shop, erp) },
    { name: "billing", body: { matchers: [member(erp, 0), member(bank, 1)] }, select: of(erp, bank) },
    {
      name: "shop-and-bank",
      body: { rule_match: "all", matchers: [member(shop, 0), member(bank, 1)] },
      select: (t: Span[]) => (of(shop)(t).length && of(bank)(t).length ? of(shop, bank)(t) : []),
    },
    { name: "flow-a", body: { matchers: flow("A", false) }, select: (t: Span[]) => t.filter((s) => s.flow === "A") },
    {
      name: "flow-a-and-below",
      body: { matchers: flow("A", true) },
      // Every A starts its chain, so the whole chain is below it.
      select: (t: Span[]) => (t.some((s) => s.flow === "A") ? t : []),
    },
    // A completion rule that names a start step: a trace without it is no
    // message of the integration. The list showed it all the same, more
    // than the card said there were.
    {
      name: "started-at-erp",
      body: { matchers: [member(erp, 0)] },
      start: "step 0",
      select: (t: Span[]) => (of(erp)(t).some((s) => s.name === "step 0") ? of(erp)(t) : []),
    },
    // The failure of another flow on the same service is not this one's.
    {
      name: "flow-b-started",
      body: { matchers: flow("B", false) },
      start: "step 0",
      select: (t: Span[]) => (of(rt)(t).some((s) => s.name === "step 0") ? t.filter((s) => s.flow === "B") : []),
    },
  ];
  const truth = (select: (t: Span[]) => Span[], from: number, to: number): [number, number] => {
    const traces = new Map<string, Span[]>();
    for (const s of sent) traces.set(s.traceId, [...(traces.get(s.traceId) ?? []), s]);
    let messages = 0;
    let failed = 0;
    for (const t of traces.values()) {
      const inside = select(t.filter((s) => s.atMs >= from && s.atMs <= to));
      if (inside.length) messages++;
      if (inside.some((s) => s.error)) failed++;
    }
    return [messages, failed];
  };
  const ids: string[] = [];
  const says = async (id: string, name: string, range: string) => {
    const q = `range=${encodeURIComponent(range)}`;
    const json = async (path: string, r: APIRequestContext = api) => {
      const resp = await r.get(`/api/v1/${path}`);
      expect(resp.ok(), `${path}: ${resp.status()}`).toBeTruthy();
      return resp.json();
    };
    const listed = async () => {
      const seen = new Map<string, boolean>();
      let rows = 0;
      let cursor: unknown;
      do {
        const resp = await api.post(`/api/v1/messages/search?${q}`, {
          data: { range, limit: 40, cursor, filters: [{ field: "integration", op: "is", value: name }] },
        });
        expect(resp.ok(), `messages of ${name}: ${resp.status()}`).toBeTruthy();
        const body = await resp.json();
        for (const r of body.results) seen.set(r.trace_id, r.has_error);
        rows += body.results.length;
        cursor = body.next_cursor;
      } while (cursor);
      expect(rows, "a message is listed once").toBe(seen.size);
      return [rows, [...seen.values()].filter(Boolean).length];
    };
    const [messages, list, detail, traffic] = await Promise.all([
      listed(),
      json(`integrations/stats?ids=${id}&${q}&series=1`),
      json(`integrations/${id}?${q}`),
      json(`integrations/${id}/traffic?${q}`),
    ]);
    const card = list.stats[0];
    return {
      card: [card.trace_count ?? 0, card.error_trace_count ?? 0],
      page: [detail.message_count, detail.error_message_count],
      graph: [traffic.messages, traffic.failed],
      list: messages,
    };
  };
  const compare = async (ranges: [string, number, number][], timeout: number) => {
    for (const [range, from, to] of ranges) {
      for (const [i, it] of integrations.entries()) {
        const want = truth(it.select, from, to);
        await expect
          .poll(() => says(ids[i], `Count ${it.name} ${run}`, range), { timeout, message: `${it.name} over ${range}`, intervals: [500, 1000, 2000] })
          .toEqual({ card: want, page: want, graph: want, list: want });
      }
    }
  };
  const iso = (t: number) => new Date(t).toISOString();
  const period = (from: number, to: number): [string, number, number] => [`${iso(from)}/${iso(to)}`, from, to];

  try {
    for (const it of integrations) {
      const resp = await api.post("/api/v1/integrations", {
        data: { slug: `count-${it.name}-${run}`, name: `Count ${it.name} ${run}`, ...it.body },
      });
      expect(resp.ok(), `create ${it.name}: ${resp.status()} ${await resp.text()}`).toBeTruthy();
      const made = await resp.json();
      ids.push(made.integration?.id ?? made.id);
      if ("start" in it) {
        const rule = await api.post(`/api/v1/integrations/${ids[ids.length - 1]}/completion-rules`, {
          data: {
            name: "done",
            severity: "warning",
            enabled: true,
            start_span_name: it.start,
            stages: [{ spans: [{ span_name: "step 9" }], require: "any" }],
            default_timeout_seconds: 86400,
            channel_ids: [],
          },
        });
        expect(rule.ok(), `rule for ${it.name}: ${rule.status()} ${await rule.text()}`).toBeTruthy();
      }
    }
    const now = Date.now();
    await compare(
      [
        ["1h", now - HOUR, now],
        ["6h", now - 6 * HOUR, now],
        ["24h", now - 24 * HOUR, now],
        ["7d", now - 168 * HOUR, now],
        ["30d", now - 720 * HOUR, now],
        // The same length as the last 24 hours, which were just read: each
        // must get its own answer.
        period(hour - 55 * HOUR, hour - 31 * HOUR),
        period(hour - 80 * HOUR, hour - 56 * HOUR),
        period(hour - 31 * HOUR, hour - 2 * HOUR),
      ],
      60_000,
    );

    // A low-traffic check counts the same messages: a dry run looks at each
    // of the last two days, and says the least and the most it saw.
    for (const [i, it] of integrations.entries()) {
      const resp = await api.post("/api/v1/alert-rules/backtest", {
        data: {
          days: 2,
          rule: {
            name: "quiet",
            signal: "trace",
            severity: "warning",
            integration_id: ids[i],
            trace_volume_spec: { threshold: 1, window_seconds: 86400 },
          },
        },
      });
      expect(resp.ok(), `dry run for ${it.name}: ${resp.status()} ${await resp.text()}`).toBeTruthy();
      const run = await resp.json();
      const to = Date.parse(run.to);
      const days = [truth(it.select, to - 48 * HOUR, to - 24 * HOUR)[0], truth(it.select, to - 24 * HOUR, to)[0]];
      expect([run.min, run.max], `low-traffic check on ${it.name}`).toEqual([Math.min(...days), Math.max(...days)]);
    }

    // The dashboard's total is the sum of what its cards say.
    let stats = new Map<string, number>();
    page.on("response", async (r) => {
      if (!/\/api\/v1\/integrations\/stats\?/.test(r.url()) || !r.ok()) return;
      for (const s of (await r.json().catch(() => ({ stats: [] }))).stats) stats.set(s.id, s.trace_count ?? 0);
    });
    await page.goto("/");
    await expect(async () => {
      expect(ids.every((id) => stats.has(id))).toBeTruthy();
      const total = [...stats.values()].reduce((a, b) => a + b, 0);
      // As a reader sees it, "12,345" under "messages / 1h".
      const tile = page.getByText(/^messages \/ \w+$/i).locator("xpath=..");
      expect(Number((await tile.innerText()).replace(/^.*\n/, "").match(/[\d.,\s]+/)![0].replace(/\D/g, ""))).toBe(total);
    }).toPass({ timeout: 30_000 });
    stats = new Map();

    // A collector comes back from an outage: five hours and a day and a
    // half late. The stored counts were made long ago and must follow: the
    // job's next tick, and a minute at most until a shared answer is renewed.
    // Read before, so that there is an answer to renew.
    const late = [period(hour - 40 * HOUR, hour - HOUR), period(hour - 9 * HOUR, hour - 4 * HOUR)];
    await Promise.all(late.flatMap(([range]) => integrations.map((it, i) => says(ids[i], `Count ${it.name} ${run}`, range))));
    await send([...batch(hour - 5 * HOUR + 30 * MIN + 20_000), ...batch(hour - 36 * HOUR + 30 * MIN + 20_000)]);
    await compare(late, 150_000);
  } finally {
    for (const id of ids) await api.delete(`/api/v1/integrations/${id}`);
  }
});
