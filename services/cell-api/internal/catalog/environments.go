// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//
// Which environments each service ran in (#49), kept by the discovery pass.

package catalog

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sluicio/sluicio-app/services/cell-api/internal/store"
)

// EnvironmentSeen is one service in one environment, the environment as
// sent.
type EnvironmentSeen struct {
	ServiceName string
	Environment string
	FirstSeen   time.Time
	LastSeen    time.Time
}

// UpsertServiceEnvironments records where services were seen. replace drops
// what was stored first: it was read with another environment attribute.
func (s *Store) UpsertServiceEnvironments(ctx context.Context, orgID uuid.UUID, items []EnvironmentSeen, replace bool) error {
	if len(items) == 0 && !replace {
		return nil
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin: %w", err)
	}
	defer tx.Rollback(ctx)
	if replace {
		if _, err := tx.Exec(ctx, `DELETE FROM service_environments WHERE organization_id = $1`, orgID); err != nil {
			return fmt.Errorf("clear service environments: %w", err)
		}
	}
	batch := &pgx.Batch{}
	for _, it := range items {
		batch.Queue(`
			INSERT INTO service_environments AS e (organization_id, service_name, environment, first_seen_at, last_seen_at)
			VALUES ($1, $2, $3, $4, $5)
			ON CONFLICT (organization_id, service_name, environment) DO UPDATE
			SET first_seen_at = LEAST(e.first_seen_at, EXCLUDED.first_seen_at),
			    last_seen_at  = GREATEST(e.last_seen_at, EXCLUDED.last_seen_at)`,
			orgID, it.ServiceName, it.Environment, it.FirstSeen, it.LastSeen)
	}
	if err := tx.SendBatch(ctx, batch).Close(); err != nil {
		return fmt.Errorf("upsert service environments: %w", err)
	}
	return tx.Commit(ctx)
}

// PruneServiceEnvironments forgets where no service was seen since before.
func (s *Store) PruneServiceEnvironments(ctx context.Context, orgID uuid.UUID, before time.Time) error {
	_, err := s.pool.Exec(ctx, `DELETE FROM service_environments WHERE organization_id = $1 AND last_seen_at < $2`, orgID, before)
	if err != nil {
		return fmt.Errorf("prune service environments: %w", err)
	}
	return nil
}

// Environments returns every environment of the org: those telemetry came
// from and those an integration declares, under their canonical names.
func (s *Store) Environments(ctx context.Context, orgID uuid.UUID) ([]string, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT DISTINCT environment FROM service_environments WHERE organization_id = $1
		UNION
		SELECT DISTINCT unnest(declared_environments) FROM integrations WHERE organization_id = $1`, orgID)
	if err != nil {
		return nil, fmt.Errorf("environments: %w", err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var env string
		if err := rows.Scan(&env); err != nil {
			return nil, err
		}
		if env = store.CanonicalEnvironment(env); !slices.Contains(out, env) {
			out = append(out, env)
		}
	}
	slices.Sort(out)
	return out, rows.Err()
}

// ServiceEnvironments returns the environments every service of the org ran
// in between from and to, by service, under their canonical names.
func (s *Store) ServiceEnvironments(ctx context.Context, orgID uuid.UUID, from, to time.Time) (map[string][]string, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT service_name, environment FROM service_environments
		WHERE organization_id = $1 AND last_seen_at >= $2 AND first_seen_at <= $3
		ORDER BY service_name, environment`, orgID, from, to)
	if err != nil {
		return nil, fmt.Errorf("service environments: %w", err)
	}
	defer rows.Close()
	out := map[string][]string{}
	for rows.Next() {
		var service, env string
		if err := rows.Scan(&service, &env); err != nil {
			return nil, err
		}
		// Two sent names can be one environment.
		if env = store.CanonicalEnvironment(env); !slices.Contains(out[service], env) {
			out[service] = append(out[service], env)
		}
	}
	return out, rows.Err()
}
