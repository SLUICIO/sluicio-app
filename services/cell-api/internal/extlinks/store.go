// SPDX-License-Identifier: FSL-1.1-Apache-2.0

package extlinks

import (
	"context"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Store is the Postgres-backed layer for external links.
type Store struct {
	pool *pgxpool.Pool
}

// NewStore returns a Store backed by the given Postgres pool.
func NewStore(pool *pgxpool.Pool) *Store {
	return &Store{pool: pool}
}

// subject names the one column a link hangs on. Column names come from
// this file only, never from a request.
type subject struct {
	column string
	value  any
}

func integrationSubject(id uuid.UUID) subject { return subject{"integration_id", id} }
func systemSubject(id uuid.UUID) subject      { return subject{"system_id", id} }
func serviceSubject(name string) subject      { return subject{"service_name", name} }

// ListForIntegration returns an integration's links in their saved order.
func (s *Store) ListForIntegration(ctx context.Context, orgID, id uuid.UUID) ([]Link, error) {
	return s.list(ctx, orgID, integrationSubject(id))
}

// ListForService returns a service's links in their saved order.
func (s *Store) ListForService(ctx context.Context, orgID uuid.UUID, name string) ([]Link, error) {
	return s.list(ctx, orgID, serviceSubject(name))
}

// ListForSystem returns a system's own links in their saved order.
func (s *Store) ListForSystem(ctx context.Context, orgID, id uuid.UUID) ([]Link, error) {
	return s.list(ctx, orgID, systemSubject(id))
}

// ReplaceForIntegration sets an integration's links to exactly links.
func (s *Store) ReplaceForIntegration(ctx context.Context, orgID, id uuid.UUID, links []Link) error {
	var ok bool
	if err := s.pool.QueryRow(ctx,
		`SELECT EXISTS (SELECT 1 FROM integrations WHERE id = $1 AND organization_id = $2)`,
		id, orgID).Scan(&ok); err != nil {
		return fmt.Errorf("check integration: %w", err)
	}
	if !ok {
		return ErrNotFound
	}
	return s.replace(ctx, orgID, integrationSubject(id), links)
}

// ReplaceForSystem sets a system's own links to exactly links.
func (s *Store) ReplaceForSystem(ctx context.Context, orgID, id uuid.UUID, links []Link) error {
	var ok bool
	if err := s.pool.QueryRow(ctx,
		`SELECT EXISTS (SELECT 1 FROM systems WHERE id = $1 AND org_id = $2)`,
		id, orgID).Scan(&ok); err != nil {
		return fmt.Errorf("check system: %w", err)
	}
	if !ok {
		return ErrNotFound
	}
	return s.replace(ctx, orgID, systemSubject(id), links)
}

// ReplaceForService sets a service's links to exactly links. Services are
// keyed by name, as for tags, so a service seen only in ClickHouse can
// carry links too.
func (s *Store) ReplaceForService(ctx context.Context, orgID uuid.UUID, name string, links []Link) error {
	if name == "" {
		return invalid("service name must not be empty")
	}
	return s.replace(ctx, orgID, serviceSubject(name), links)
}

// ListForSystemMembers returns the links of the services attached to a
// system, so a service made into a system keeps showing its links there.
// They are read through services.system_id rather than copied, so
// detaching the service takes them away again.
func (s *Store) ListForSystemMembers(ctx context.Context, orgID, systemID uuid.UUID) ([]MemberLink, error) {
	const q = `
		SELECT l.service_name, l.label, l.url
		FROM external_links l
		JOIN services sv ON sv.organization_id = l.organization_id AND sv.service_name = l.service_name
		WHERE l.organization_id = $1 AND sv.system_id = $2
		ORDER BY l.service_name, l.position
	`
	rows, err := s.pool.Query(ctx, q, orgID, systemID)
	if err != nil {
		return nil, fmt.Errorf("list system member links: %w", err)
	}
	defer rows.Close()
	out := make([]MemberLink, 0)
	for rows.Next() {
		var m MemberLink
		if err := rows.Scan(&m.Service, &m.Label, &m.URL); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// ListAllForIntegrations returns every integration's links in the org,
// keyed by integration. For the export and the list readers, so they need
// one round trip rather than one per integration.
func (s *Store) ListAllForIntegrations(ctx context.Context, orgID uuid.UUID) (map[uuid.UUID][]Link, error) {
	out := map[uuid.UUID][]Link{}
	err := s.each(ctx, `
		SELECT integration_id, label, url FROM external_links
		WHERE organization_id = $1 AND integration_id IS NOT NULL
		ORDER BY integration_id, position`, orgID,
		func(rows pgx.Rows) error {
			var id uuid.UUID
			var l Link
			if err := rows.Scan(&id, &l.Label, &l.URL); err != nil {
				return err
			}
			out[id] = append(out[id], l)
			return nil
		})
	return out, err
}

// ListAllForServices returns every service's links in the org, keyed by
// service name.
func (s *Store) ListAllForServices(ctx context.Context, orgID uuid.UUID) (map[string][]Link, error) {
	out := map[string][]Link{}
	err := s.each(ctx, `
		SELECT service_name, label, url FROM external_links
		WHERE organization_id = $1 AND service_name IS NOT NULL
		ORDER BY service_name, position`, orgID,
		func(rows pgx.Rows) error {
			var name string
			var l Link
			if err := rows.Scan(&name, &l.Label, &l.URL); err != nil {
				return err
			}
			out[name] = append(out[name], l)
			return nil
		})
	return out, err
}

// ListAllForSystems returns every system's own links in the org, keyed by
// system.
func (s *Store) ListAllForSystems(ctx context.Context, orgID uuid.UUID) (map[uuid.UUID][]Link, error) {
	out := map[uuid.UUID][]Link{}
	err := s.each(ctx, `
		SELECT system_id, label, url FROM external_links
		WHERE organization_id = $1 AND system_id IS NOT NULL
		ORDER BY system_id, position`, orgID,
		func(rows pgx.Rows) error {
			var id uuid.UUID
			var l Link
			if err := rows.Scan(&id, &l.Label, &l.URL); err != nil {
				return err
			}
			out[id] = append(out[id], l)
			return nil
		})
	return out, err
}

func (s *Store) list(ctx context.Context, orgID uuid.UUID, sub subject) ([]Link, error) {
	out := make([]Link, 0)
	err := s.each(ctx, `
		SELECT label, url FROM external_links
		WHERE organization_id = $1 AND `+sub.column+` = $2
		ORDER BY position`, orgID,
		func(rows pgx.Rows) error {
			var l Link
			if err := rows.Scan(&l.Label, &l.URL); err != nil {
				return err
			}
			out = append(out, l)
			return nil
		}, sub.value)
	return out, err
}

func (s *Store) replace(ctx context.Context, orgID uuid.UUID, sub subject, links []Link) error {
	links, err := Normalize(links)
	if err != nil {
		return err
	}
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx,
			`DELETE FROM external_links WHERE organization_id = $1 AND `+sub.column+` = $2`,
			orgID, sub.value); err != nil {
			return fmt.Errorf("clear links: %w", err)
		}
		for i, l := range links {
			if _, err := tx.Exec(ctx,
				`INSERT INTO external_links (organization_id, `+sub.column+`, label, url, position)
				 VALUES ($1, $2, $3, $4, $5)`,
				orgID, sub.value, l.Label, l.URL, i); err != nil {
				return fmt.Errorf("insert link: %w", err)
			}
		}
		return nil
	})
}

func (s *Store) each(ctx context.Context, q string, orgID uuid.UUID, scan func(pgx.Rows) error, extra ...any) error {
	args := append([]any{orgID}, extra...)
	rows, err := s.pool.Query(ctx, q, args...)
	if err != nil {
		return fmt.Errorf("list links: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		if err := scan(rows); err != nil {
			return err
		}
	}
	return rows.Err()
}
