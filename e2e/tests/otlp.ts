// SPDX-License-Identifier: Apache-2.0
//
// Minimal OTLP/HTTP protobuf encoder — just enough of
// ExportTraceServiceRequest to emit spans from a test (cell-ingest
// accepts protobuf only; JSON-encoded OTLP is deliberately rejected).
// Field numbers follow opentelemetry-proto trace/v1/trace.proto.
import crypto from "node:crypto";

function varint(n: bigint): number[] {
  const out: number[] = [];
  let v = n;
  for (;;) {
    const b = Number(v & 0x7fn);
    v >>= 7n;
    if (v === 0n) {
      out.push(b);
      return out;
    }
    out.push(b | 0x80);
  }
}

const tag = (field: number, wire: number): number[] => varint(BigInt((field << 3) | wire));
const lenDelim = (field: number, payload: Uint8Array): Uint8Array =>
  Buffer.concat([Buffer.from(tag(field, 2)), Buffer.from(varint(BigInt(payload.length))), payload]);
const str = (field: number, s: string): Uint8Array => lenDelim(field, Buffer.from(s, "utf8"));
const uvarintField = (field: number, n: bigint): Uint8Array =>
  Buffer.concat([Buffer.from(tag(field, 0)), Buffer.from(varint(n))]);
function fixed64(field: number, n: bigint): Uint8Array {
  const b = Buffer.alloc(8);
  b.writeBigUInt64LE(n);
  return Buffer.concat([Buffer.from(tag(field, 1)), b]);
}

// KeyValue{key=1, value=2:AnyValue{string_value=1 | int_value=3}}
function kvString(key: string, value: string): Uint8Array {
  return Buffer.concat([str(1, key), lenDelim(2, str(1, value))]);
}
function kvInt(key: string, value: bigint): Uint8Array {
  return Buffer.concat([str(1, key), lenDelim(2, uvarintField(3, value))]);
}

export interface SpanInput {
  name: string;
  error?: boolean;
  attrs?: Record<string, string | number>;
  /** epoch ms; defaults to now */
  atMs?: number;
  /** 32 hex chars. Give several spans the same one to make them one
   *  trace - the default is a fresh id per span, so each is its own. */
  traceId?: string;
  /** 16 hex chars each, for a span that is a child of another. */
  spanId?: string;
  parentSpanId?: string;
  /** defaults to server */
  kind?: keyof typeof SPAN_KINDS;
}

// SpanKind in trace.proto.
const SPAN_KINDS = { internal: 1n, server: 2n, client: 3n, producer: 4n, consumer: 5n } as const;

// Resource{attributes(1): KeyValue}, service.name first, wrapped in the
// resource field (1) of ResourceSpans / ResourceMetrics.
function encodeResource(service: string, resourceAttrs: Record<string, string>): Uint8Array {
  const attrs = [lenDelim(1, kvString("service.name", service))];
  for (const [k, v] of Object.entries(resourceAttrs)) attrs.push(lenDelim(1, kvString(k, v)));
  return lenDelim(1, Buffer.concat(attrs));
}

// Builds an ExportTraceServiceRequest with one resource (service.name,
// plus any resourceAttrs such as deployment.environment) carrying
// `spans`, each as its own root span/trace unless it names a traceId of
// its own.
export function encodeTraceExport(
  service: string,
  spans: SpanInput[],
  resourceAttrs: Record<string, string> = {},
): Buffer {
  const resource = encodeResource(service, resourceAttrs);
  const encoded = spans.map((s) => {
    const at = BigInt(s.atMs ?? Date.now()) * 1_000_000n;
    const parts: Uint8Array[] = [
      lenDelim(1, s.traceId ? Buffer.from(s.traceId, "hex") : crypto.randomBytes(16)), // trace_id
      lenDelim(2, s.spanId ? Buffer.from(s.spanId, "hex") : crypto.randomBytes(8)), // span_id
      ...(s.parentSpanId ? [lenDelim(4, Buffer.from(s.parentSpanId, "hex"))] : []), // parent_span_id
      str(5, s.name),
      uvarintField(6, SPAN_KINDS[s.kind ?? "server"]), // kind
      fixed64(7, at - 25_000_000n), // start
      fixed64(8, at), // end
    ];
    for (const [k, v] of Object.entries(s.attrs ?? {})) {
      parts.push(lenDelim(9, typeof v === "number" ? kvInt(k, BigInt(v)) : kvString(k, v)));
    }
    if (s.error) {
      // Status{message=2, code=3=STATUS_CODE_ERROR}
      parts.push(lenDelim(15, Buffer.concat([str(2, "e2e-induced failure"), uvarintField(3, 2n)])));
    }
    return lenDelim(2, Buffer.concat(parts)); // ScopeSpans.spans = 2
  });
  const scopeSpans = lenDelim(2, Buffer.concat([lenDelim(1, str(1, "e2e-otlp")), ...encoded]));
  const resourceSpans = lenDelim(1, Buffer.concat([resource, scopeSpans]));
  return Buffer.from(resourceSpans);
}

export interface GaugePointInput {
  name: string;
  value: number;
  attrs?: Record<string, string>;
  /** epoch ms; defaults to now */
  atMs?: number;
}

// Builds an ExportMetricsServiceRequest with one resource carrying one
// gauge per point. Field numbers follow metrics/v1/metrics.proto:
// ResourceMetrics{resource=1, scope_metrics=2}, ScopeMetrics{scope=1,
// metrics=2}, Metric{name=1, gauge=5}, Gauge{data_points=1},
// NumberDataPoint{time_unix_nano=3, as_double=4, attributes=7}.
export function encodeGaugeExport(
  service: string,
  points: GaugePointInput[],
  resourceAttrs: Record<string, string> = {},
): Buffer {
  const resource = encodeResource(service, resourceAttrs);
  const metrics = points.map((p) => {
    const at = BigInt(p.atMs ?? Date.now()) * 1_000_000n;
    const v = Buffer.alloc(8);
    v.writeDoubleLE(p.value);
    const dp: Uint8Array[] = [fixed64(3, at), Buffer.concat([Buffer.from(tag(4, 1)), v])];
    for (const [k, val] of Object.entries(p.attrs ?? {})) dp.push(lenDelim(7, kvString(k, val)));
    const gauge = lenDelim(5, lenDelim(1, Buffer.concat(dp)));
    return lenDelim(2, Buffer.concat([str(1, p.name), gauge]));
  });
  const scopeMetrics = lenDelim(2, Buffer.concat([lenDelim(1, str(1, "e2e-otlp")), ...metrics]));
  return Buffer.from(lenDelim(1, Buffer.concat([resource, scopeMetrics])));
}
