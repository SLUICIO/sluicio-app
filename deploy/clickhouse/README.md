# ClickHouse server configuration

`sluicio.xml` is the configuration every Sluicio deployment gives its bundled ClickHouse, in `/etc/clickhouse-server/config.d/`.

ClickHouse keeps its own logs in tables in the `system` database. By default nothing deletes them, and at its default trace level `system.text_log` alone reaches gigabytes within weeks. They are not telemetry: the usage page and the storage limit do not count them, so they fill the disk unnoticed. This configuration logs at warning level, switches off the logs that are only for debugging ClickHouse itself, and keeps the query, part and error logs for 7 days.

The compose files carry the same XML inline (`SLUICIO_CLICKHOUSE_CONFIG`, written to `config.d/sluicio.xml` by the service's entrypoint) so that each stays a single file you can download; the Helm chart mounts `files/clickhouse-sluicio.xml` from a ConfigMap. `TestEveryDeploymentConfiguresClickHouse` keeps them identical to this file. Change them together.

Turning a log off does not delete its table. cell-ingest drops the switched-off log tables, and the copies ClickHouse sets aside when a log's settings change (`query_log_0`), once nothing has written to them for an hour, so a log that is still on is never dropped.

## Insert and merge memory

On the smallest box Sluicio supports (2 CPU, 3 GB) ClickHouse refused inserts with `MEMORY_LIMIT_EXCEEDED` during bursts, such as a collector catching up after an outage. Reads never ran out of memory; writes did. Writing a part of the traces table holds a compressed buffer and a file buffer for every column file it writes, and the span attribute maps make that several dozen files, so most of the memory of an insert or a merge is buffers whose size does not depend on how many rows they write: about 225 MiB for an insert of 10,000 spans and 280 MiB for a merge. With eight writers catching up at once, up to fourteen merges ran beside them. The `merge_tree` section bounds both, for every MergeTree table:

- `max_compress_block_size` 262144 (ClickHouse's default is 1 MiB) sizes those buffers. An insert of 10,000 spans takes 127 MiB instead of 225 MiB. The traces table is about 3% larger on disk.
- `vertical_merge_algorithm_min_rows_to_activate` 1 (default 131,072) merges a table with 11 or more columns outside its sort key (traces and metrics) column by column whatever the size of the merge, as ClickHouse already does for large merges, so a merge holds one column's buffers at a time instead of all of them: about 100 MiB instead of 280 MiB. The small merges that follow a burst are the ones that ran horizontally before; they take no longer this way.

Both cost a little and help on any size of box, so they are not tied to the box's memory. They change nothing on disk that a later version needs to read differently, and they apply to existing tables when ClickHouse restarts.

## Cache memory

ClickHouse remembers where data lies in its files (marks) in two caches, one for columns and one for skip indexes. ClickHouse 24.8 keeps the entries of data files that have since been merged into larger ones and deleted, and new telemetry is merged all the time, so the caches grow at a steady intake: after six rounds of inserts, reads and a merge a table that needed 6 entries had 210. By default each may grow to half the server's memory. Together they may then take all of it: ClickHouse does not empty them to make room for a query, it refuses the query. On a 2 GiB ClickHouse with 37 million rows they were 60% of its allocated memory five days after a restart.

`cache_size_to_ram_max_ratio` 0.125 lets each cache take an eighth of the server's memory instead (the container's limit where it has one): 256 MiB each at 2 GiB, 512 MiB at 4 GiB. It only lowers ClickHouse's own maximum of 5 GiB each. The oldest entries make room, mostly those of deleted files: a month of 40 million rows, read by three people, needed under 1 MiB. A mark that is no longer in the cache is read from disk again.
