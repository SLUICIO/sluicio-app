-- SPDX-License-Identifier: FSL-1.1-Apache-2.0
--
-- A skip index on StatusCode, so a read for error spans skips the blocks
-- that hold none.
--
-- Status, the Errors page and an integration's overview ask which
-- services carry unacknowledged errors over weeks of spans, on every
-- refresh. The sort key leads with the service and the span name, not
-- the time or the status, so without this index every span in the table
-- was read to find a handful of errors. Errors are rare, so most blocks
-- carry no Error value and are skipped.
--
-- MATERIALIZE builds the index for parts written before it, as a
-- background mutation; until it has run those parts are read in full,
-- as before.
ALTER TABLE traces ADD INDEX IF NOT EXISTS idx_status StatusCode TYPE set(8) GRANULARITY 1;
ALTER TABLE traces MATERIALIZE INDEX idx_status;
