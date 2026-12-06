-- SPDX-License-Identifier: FSL-1.1-Apache-2.0
--
-- What the trace-completion evaluator knows about each rule's messages,
-- so a tick reads only the spans that arrived since the last one.
--
-- The evaluator used to group every span of the integration by trace over
-- the rule's lookback (four times its longest SLA) every 30 seconds, and
-- the integration page's chips ran the same scan on every refresh: a rule
-- with a six-hour SLA re-read a day of traffic twice a minute. Now:
--
--   trace_completion_open      the messages still in flight (pending or
--                              delayed), with when each span of each stage
--                              was first seen, plus those completed in the
--                              last few minutes (state 'done') so a message
--                              seen again in the next tick's overlap is
--                              not counted twice. Bounded by the messages
--                              in flight, not by traffic or retention.
--   trace_completion_counts    completed messages per minute of their
--                              start, for the chips; kept for the lookback.
--   trace_completion_progress  how far each rule has read (scanned_until),
--                              the definition it was read for, and when it
--                              was last rebuilt by a full scan.
--
-- A completed message keeps no row of its own beyond a few minutes, so
-- this stays small however many messages the integration carries.

CREATE TABLE IF NOT EXISTS trace_completion_open (
    rule_id     UUID NOT NULL REFERENCES alert_rules(id) ON DELETE CASCADE,
    trace_id    TEXT NOT NULL,
    baseline_at TIMESTAMPTZ NOT NULL,
    environment TEXT NOT NULL DEFAULT '',
    state       TEXT NOT NULL CHECK (state IN ('pending', 'delayed', 'done')),
    stage       INT NOT NULL DEFAULT 0,
    sightings   JSONB NOT NULL,
    updated_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (rule_id, trace_id)
);
CREATE INDEX IF NOT EXISTS trace_completion_open_rule_state
    ON trace_completion_open (rule_id, state, baseline_at);

CREATE TABLE IF NOT EXISTS trace_completion_counts (
    rule_id     UUID NOT NULL REFERENCES alert_rules(id) ON DELETE CASCADE,
    bucket      TIMESTAMPTZ NOT NULL,
    environment TEXT NOT NULL DEFAULT '',
    completed   INT NOT NULL DEFAULT 0,
    PRIMARY KEY (rule_id, bucket, environment)
);

CREATE TABLE IF NOT EXISTS trace_completion_progress (
    rule_id       UUID PRIMARY KEY REFERENCES alert_rules(id) ON DELETE CASCADE,
    definition    TEXT NOT NULL,
    scanned_until TIMESTAMPTZ NOT NULL,
    reconciled_at TIMESTAMPTZ NOT NULL,
    updated_at    TIMESTAMPTZ NOT NULL DEFAULT now()
);
