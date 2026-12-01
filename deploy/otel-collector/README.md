# OTel Collector recipes

Example OpenTelemetry Collector configurations that ship telemetry to a Sluicio cell. They are templates to adapt to your environment.

License: Apache-2.0.

## Files

- [`push-to-cell.yaml`](./push-to-cell.yaml): receive OTLP locally and forward traces, metrics and logs to the cell over OTLP/HTTP with an ingest key. Written for collector v0.146.0 or later; on an older collector the exporter's type is `otlphttp` instead of `otlp_http`.

The cell takes OTLP over HTTP only, so an exporter of type `otlp_grpc` (`otlp` before v0.146.0) cannot reach it. Settings, Ingestion in Sluicio generates the same exporter with a new key filled in, written for the collector version set there.
