// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//
// Package clickhouse provides a small wrapper around the official
// ClickHouse Go driver. It centralizes connection setup so every
// service uses the same options, and exposes an in-process migration
// runner that applies the embedded schema files at startup.
package clickhouse

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
)

// Config describes how to connect to ClickHouse.
type Config struct {
	// Endpoint is the ClickHouse host[:port]. Defaults to 127.0.0.1:9000.
	Endpoint string
	// Database is the ClickHouse database name. Defaults to telemetry.
	Database string
	// Username is the ClickHouse user. Defaults to default.
	Username string
	// Password is the ClickHouse password. Defaults to empty.
	Password string
	// DialTimeout for opening the connection. Defaults to 5s.
	DialTimeout time.Duration
	// MaxMemoryUsage is the per-query memory ceiling in bytes. Defaults
	// to 2 GB; raise it on a host with room. See Open for why spilling
	// matters more than the ceiling itself.
	MaxMemoryUsage int64
	// Priority is sent with every query on this connection when above
	// zero. cell-api sets InteractivePriority so its background loops,
	// which lower theirs with WithBackground, yield to page reads.
	// cell-ingest leaves it at zero: its inserts take no part.
	Priority int
}

// ConfigFromEnv loads a ClickHouse config from the standard environment
// variables our services use:
//
//	CLICKHOUSE_ENDPOINT  host[:port]   (default 127.0.0.1:9000)
//	CLICKHOUSE_DATABASE  string        (default telemetry)
//	CLICKHOUSE_USERNAME  string        (default default)
//	CLICKHOUSE_PASSWORD  string
func ConfigFromEnv() Config {
	return Config{
		Endpoint:    envOr("CLICKHOUSE_ENDPOINT", "127.0.0.1:9000"),
		Database:    envOr("CLICKHOUSE_DATABASE", "telemetry"),
		Username:    envOr("CLICKHOUSE_USERNAME", "default"),
		Password:    os.Getenv("CLICKHOUSE_PASSWORD"),
		DialTimeout: 5 * time.Second,
		// CLICKHOUSE_MAX_MEMORY_USAGE, in bytes.
		MaxMemoryUsage: envInt64("CLICKHOUSE_MAX_MEMORY_USAGE", 2_000_000_000),
	}
}

func envInt64(key string, fallback int64) int64 {
	if v := os.Getenv(key); v != "" {
		if n, err := strconv.ParseInt(v, 10, 64); err == nil && n > 0 {
			return n
		}
	}
	return fallback
}

func envOr(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

// Open opens a ClickHouse connection and verifies it with a Ping. The
// returned driver.Conn can be used concurrently by multiple goroutines.
func Open(ctx context.Context, cfg Config) (driver.Conn, error) {
	if cfg.Endpoint == "" {
		cfg.Endpoint = "127.0.0.1:9000"
	}
	if cfg.Database == "" {
		cfg.Database = "telemetry"
	}
	if cfg.MaxMemoryUsage <= 0 {
		cfg.MaxMemoryUsage = 2_000_000_000
	}
	maxMem := cfg.MaxMemoryUsage
	if cfg.Username == "" {
		cfg.Username = "default"
	}
	if cfg.DialTimeout == 0 {
		cfg.DialTimeout = 5 * time.Second
	}

	// clickhouse-go requires "host:port" — default the port if the caller
	// only supplied a host.
	if !strings.Contains(cfg.Endpoint, ":") {
		cfg.Endpoint = net.JoinHostPort(cfg.Endpoint, "9000")
	}

	conn, err := clickhouse.Open(&clickhouse.Options{
		Addr: []string{cfg.Endpoint},
		Auth: clickhouse.Auth{
			Database: cfg.Database,
			Username: cfg.Username,
			Password: cfg.Password,
		},
		DialTimeout: cfg.DialTimeout,
		Compression: &clickhouse.Compression{Method: clickhouse.CompressionLZ4},
		// Server-side guardrails on every query so a runaway can't
		// hold a worker indefinitely. The numbers are conservative
		// ceilings, not target costs — well-formed reads finish far
		// under each. A long-running maintenance task can override
		// via a per-query Settings map if needed later.
		Settings: withPriority(cfg.Priority, clickhouse.Settings{
			"max_execution_time": 30,             // seconds wall clock
			"max_rows_to_read":   2_000_000_000,  // 2B row hard cap
			"max_bytes_to_read":  50_000_000_000, // 50GB hard cap
			"read_overflow_mode": "throw",
			// The text and the parse tree a query may have. A reader who
			// sees part of the estate carries one condition per granted
			// integration, repeated in each pass of the message search,
			// and with many grants that outgrew the server's default of
			// 256 KB: the statement was cut off and refused as a syntax
			// error, however little telemetry there was.
			"max_query_size":            8 << 20,
			"max_ast_elements":          1_000_000,
			"max_expanded_ast_elements": 5_000_000,
			// Per-query ceiling. This is OURS, not the server's: a
			// customer whose host had memory to spare still met
			// "Memory limit (for query) exceeded ... maximum: 1.86 GiB"
			// and had no way to raise it. Now CLICKHOUSE_MAX_MEMORY_USAGE.
			"max_memory_usage": maxMem,
			// Spill the GROUP BY to disk instead of throwing when it
			// grows past half the ceiling. Without this an aggregation
			// that needs one byte more than the limit fails outright,
			// which is how a message search on a busy service turned
			// into a 500 rather than a slow page.
			"max_bytes_before_external_group_by": maxMem / 2,
			"max_bytes_before_external_sort":     maxMem / 2,
			"group_by_overflow_mode":             "throw",
			// ClickHouse 24.8 crashes (SIGILL, the whole server) on a read
			// that groups by a constant over a UNION ALL and mixes -Merge
			// of stored aggregate states with a plain aggregate: exactly the
			// rollup reads, which name each slice with toString(?) AS k and
			// sum the span counts beside uniqMerge. Reproduced on every
			// round of six such reads, and never in 360 runs with this
			// optimisation off. Grouping by a constant gains nothing worth
			// a cell.
			"optimize_group_by_constant_keys": 0,
		}),
	})
	if err != nil {
		return nil, fmt.Errorf("clickhouse.Open: %w", err)
	}

	pingCtx, cancel := context.WithTimeout(ctx, cfg.DialTimeout)
	defer cancel()
	if err := conn.Ping(pingCtx); err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("clickhouse ping: %w", err)
	}

	return conn, nil
}

// EnsureDatabase issues CREATE DATABASE IF NOT EXISTS against a server
// connection (one connected without a Database). It is a convenience
// for local development where the target database may not yet exist.
//
// In production, Postgres-style provisioning should create the database
// up front via the operator or an init job.
func EnsureDatabase(ctx context.Context, cfg Config) error {
	bootstrapCfg := cfg
	bootstrapCfg.Database = "default"
	conn, err := Open(ctx, bootstrapCfg)
	if err != nil {
		return err
	}
	defer conn.Close()

	if cfg.Database == "" {
		return errors.New("clickhouse: target database name is empty")
	}
	return conn.Exec(ctx, "CREATE DATABASE IF NOT EXISTS "+quoteIdentifier(cfg.Database))
}

func quoteIdentifier(s string) string {
	return "`" + strings.ReplaceAll(s, "`", "``") + "`"
}

// withPriority adds the connection's query priority to its settings, when
// one is configured.
func withPriority(priority int, s clickhouse.Settings) clickhouse.Settings {
	if priority > 0 {
		s["priority"] = priority
	}
	return s
}
