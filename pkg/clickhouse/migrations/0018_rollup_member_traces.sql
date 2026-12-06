-- SPDX-License-Identifier: FSL-1.1-Apache-2.0
--
-- Each rollup row also keeps, per member service, the distinct traces of
-- the integration's slice that service took part in (and those that
-- failed), as mergeable states.
--
-- The integration page's member list and flow graph show each member's
-- traffic inside the integration. For an integration with conditions that
-- was a read of every span of the members over the window, filtered to the
-- traces the conditions select, on every view: the same shape of scan that
-- reached the 30 s limit for the open errors at 120M stored spans. The
-- rollup job reads those spans anyway. A member counts every trace of the
-- slice it has a span in, so a downstream service whose own spans carry no
-- condition attribute still shows the messages it handled.
--
-- Rows written before this column hold empty states. cell-api records from
-- which hour on the rows have it (integration_rollup_state.complete_from)
-- and reads older hours from spans while it rebuilds them.
ALTER TABLE integration_hourly
    ADD COLUMN IF NOT EXISTS MemberTraces AggregateFunction(uniqMap, Map(String, String)) AFTER ServiceErrors;

ALTER TABLE integration_hourly
    ADD COLUMN IF NOT EXISTS MemberErrorTraces AggregateFunction(uniqMap, Map(String, String)) AFTER MemberTraces;

ALTER TABLE integration_minutely
    ADD COLUMN IF NOT EXISTS MemberTraces AggregateFunction(uniqMap, Map(String, String)) AFTER ServiceErrors;

ALTER TABLE integration_minutely
    ADD COLUMN IF NOT EXISTS MemberErrorTraces AggregateFunction(uniqMap, Map(String, String)) AFTER MemberTraces;
