// SPDX-License-Identifier: FSL-1.1-Apache-2.0

package schemas

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sluicio/sluicio-app/services/cell-api/internal/store"
)

// flowRetention is how long the hourly figures are kept, as long as the
// other hourly rollups.
const flowRetention = 31 * 24 * time.Hour

// sightingIDs maps an organization's sightings to their handles.
func sightingIDs(ctx context.Context, tx pgx.Tx, orgID uuid.UUID) (map[sighting]int64, error) {
	rows, err := tx.Query(ctx, `SELECT id, attribute, value, service_name, span_kind, environment FROM schema_sightings WHERE organization_id = $1`, orgID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[sighting]int64{}
	for rows.Next() {
		var id int64
		var k sighting
		if err := rows.Scan(&id, &k.attribute, &k.value, &k.service, &k.kind, &k.environment); err != nil {
			return nil, err
		}
		out[k] = id
	}
	return out, rows.Err()
}

// underDiscovery runs write unless the setting was saved since st was read.
func (s *Store) underDiscovery(ctx context.Context, orgID uuid.UUID, st DiscoveryState, write func(tx pgx.Tx) error) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if err := lockDiscovery(ctx, tx, orgID); err != nil {
			return err
		}
		now, err := getDiscovery(ctx, tx, orgID)
		if err != nil {
			return err
		}
		if !now.UpdatedAt.Equal(st.UpdatedAt) {
			return ErrDiscoveryChanged
		}
		return write(tx)
	})
}

// RecordFlow replaces what is stored for the hour f covers, and marks the
// flow as read up to until. A message type without a sighting is left out:
// its value was ignored, or had no room.
func (s *Store) RecordFlow(ctx context.Context, orgID uuid.UUID, st DiscoveryState, f *Flow, until time.Time) error {
	f.foldDestinations()
	return s.underDiscovery(ctx, orgID, st, func(tx pgx.Tx) error {
		ids, err := sightingIDs(ctx, tx, orgID)
		if err != nil {
			return err
		}
		for _, q := range []string{
			`DELETE FROM schema_traffic t USING schema_sightings x WHERE x.id = t.sighting_id AND x.organization_id = $1 AND (t.hour = $2 OR t.hour < $3)`,
			`DELETE FROM schema_pairs p USING schema_sightings x WHERE x.id = p.to_id AND x.organization_id = $1
			   AND ((p.hour = $2 AND p.relation <> 'same_id') OR p.hour < $3)`,
		} {
			if _, err := tx.Exec(ctx, q, orgID, f.from, until.Add(-flowRetention)); err != nil {
				return err
			}
		}
		traffic := make([][]any, 0, len(f.traffic))
		for k, t := range f.traffic {
			if id, ok := ids[k.sighting]; ok {
				traffic = append(traffic, []any{id, f.from, k.destination, int64(t.spans), t.first, t.last})
			}
		}
		if _, err := tx.CopyFrom(ctx, pgx.Identifier{"schema_traffic"},
			[]string{"sighting_id", "hour", "destination", "spans", "first_seen_at", "last_seen_at"}, pgx.CopyFromRows(traffic)); err != nil {
			return err
		}
		pairs := make([][]any, 0, len(f.pairs))
		for k, t := range f.pairs {
			from, ok1 := ids[k.from]
			to, ok2 := ids[k.to]
			if ok1 && ok2 {
				pairs = append(pairs, []any{k.relation, from, to, f.from, int64(t.spans), t.last})
			}
		}
		if _, err := tx.CopyFrom(ctx, pgx.Identifier{"schema_pairs"},
			[]string{"relation", "from_id", "to_id", "hour", "spans", "last_seen_at"}, pgx.CopyFromRows(pairs)); err != nil {
			return err
		}
		return saveMark(ctx, tx, orgID, flowMark, until)
	})
}

// UnjoinedServices are the services on either side of a schema that one
// sends and another receives without a trace between them: the ones whose
// message ids are worth comparing.
func (s *Store) UnjoinedServices(ctx context.Context, orgID uuid.UUID) ([]string, error) {
	rows, err := s.pool.Query(ctx, `
		WITH ends AS (
		    SELECT DISTINCT schema_id, service_name, span_kind IN ('producer', 'client') AS sends
		    FROM schema_sightings WHERE organization_id = $1 AND span_kind <> 'internal'
		), joined AS (
		    SELECT DISTINCT a.schema_id, a.service_name AS source, b.service_name AS target
		    FROM schema_pairs p
		    JOIN schema_sightings a ON a.id = p.from_id
		    JOIN schema_sightings b ON b.id = p.to_id
		    WHERE p.relation = 'handoff' AND a.organization_id = $1
		), open AS (
		    SELECT p.service_name AS source, c.service_name AS target
		    FROM ends p JOIN ends c ON c.schema_id = p.schema_id AND p.sends AND NOT c.sends AND c.service_name <> p.service_name
		    WHERE NOT EXISTS (SELECT 1 FROM joined j WHERE j.schema_id = p.schema_id AND j.source = p.service_name AND j.target = c.service_name)
		)
		SELECT source FROM open UNION SELECT target FROM open ORDER BY 1`, orgID)
	if err != nil {
		return nil, fmt.Errorf("unjoined schema services: %w", err)
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// RecordIDMatches replaces the id matches of the messages received in
// [from, until).
func (s *Store) RecordIDMatches(ctx context.Context, orgID uuid.UUID, st DiscoveryState, from, until time.Time, matches []store.SchemaIDMatch) error {
	return s.underDiscovery(ctx, orgID, st, func(tx pgx.Tx) error {
		ids, err := sightingIDs(ctx, tx, orgID)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
			DELETE FROM schema_pairs p USING schema_sightings x
			WHERE x.id = p.to_id AND x.organization_id = $1 AND p.relation = 'same_id' AND p.hour >= $2 AND p.hour < $3`, orgID, from, until); err != nil {
			return err
		}
		key := func(v store.SchemaValue) sighting {
			return sighting{v.Attribute, v.Value, v.ServiceName, v.SpanKind, v.Environment}
		}
		batch := &pgx.Batch{}
		for _, m := range matches {
			a, ok1 := ids[key(m.Sent)]
			b, ok2 := ids[key(m.Received)]
			// An exchange's id follows it through several message types;
			// only the one both sides name is this message.
			if !ok1 || !ok2 || st.Config.NameFor(m.Sent.Value) != st.Config.NameFor(m.Received.Value) {
				continue
			}
			batch.Queue(`
				INSERT INTO schema_pairs (relation, from_id, to_id, hour, spans, last_seen_at) VALUES ('same_id', $1, $2, $3, $4, $5)
				ON CONFLICT (from_id, to_id, relation, hour) DO UPDATE SET spans = EXCLUDED.spans, last_seen_at = EXCLUDED.last_seen_at`,
				a, b, m.Hour, int64(m.Matches), m.LastSeenAt)
		}
		if err := tx.SendBatch(ctx, batch).Close(); err != nil {
			return err
		}
		return saveMark(ctx, tx, orgID, idMark, until)
	})
}

// TopologyQuery is what the topology is read for.
type TopologyQuery struct {
	From, To time.Time
	// InEnvironment narrows it to some environments; nil takes them all.
	InEnvironment func(env string) bool
	// CanSee reports the services the reader may know about.
	CanSee func(service string) bool
}

// Topology works out how schemas lead to each other in a period.
func (s *Store) Topology(ctx context.Context, orgID uuid.UUID, q TopologyQuery) (Topology, error) {
	in := topologyInput{
		names: map[uuid.UUID]TopologySchema{}, handlers: map[uuid.UUID][]string{}, ever: map[everKey][]string{},
		period: q.To.Sub(q.From), inEnvironment: q.InEnvironment, canSee: q.CanSee,
	}
	st, err := s.GetDiscovery(ctx, orgID)
	if err != nil {
		return Topology{}, err
	}
	in.window = st.Config.Window()
	from := q.From.Truncate(time.Hour)

	fail := func(err error) (Topology, error) { return Topology{}, fmt.Errorf("schema topology: %w", err) }
	rows, err := s.pool.Query(ctx, `SELECT id, name, version FROM schemas WHERE organization_id = $1`, orgID)
	if err != nil {
		return fail(err)
	}
	var n TopologySchema
	if _, err := pgx.ForEachRow(rows, []any{&n.ID, &n.Name, &n.Version}, func() error {
		in.names[n.ID] = n
		return nil
	}); err != nil {
		return fail(err)
	}

	var schema uuid.UUID
	var service, kind, env string
	var last time.Time
	rows, err = s.pool.Query(ctx, `SELECT schema_id, service_name, span_kind, environment, last_seen_at FROM schema_sightings WHERE organization_id = $1`, orgID)
	if err != nil {
		return fail(err)
	}
	if _, err := pgx.ForEachRow(rows, []any{&schema, &service, &kind, &env, &last}, func() error {
		e := store.CanonicalEnvironment(env)
		dir := DirectionOf(kind)
		k := everKey{schema, service, dir}
		if !slices.Contains(in.ever[k], e) {
			in.ever[k] = append(in.ever[k], e)
		}
		if dir == DirectionHandles && !last.Before(q.From) && (q.InEnvironment == nil || q.InEnvironment(e)) && !slices.Contains(in.handlers[schema], service) {
			in.handlers[schema] = append(in.handlers[schema], service)
		}
		return nil
	}); err != nil {
		return fail(err)
	}

	var h seenHour
	var spans int64
	rows, err = s.pool.Query(ctx, `
		SELECT x.schema_id, x.service_name, x.span_kind, x.environment, t.destination, t.hour, t.spans, t.first_seen_at, t.last_seen_at
		FROM schema_traffic t JOIN schema_sightings x ON x.id = t.sighting_id
		WHERE x.organization_id = $1 AND t.hour >= $2 AND t.hour <= $3`, orgID, from, q.To)
	if err != nil {
		return fail(err)
	}
	if _, err := pgx.ForEachRow(rows, []any{&h.schema, &h.service, &kind, &env, &h.destination, &h.hour, &spans, &h.first, &h.last}, func() error {
		h.direction, h.environment, h.spans = DirectionOf(kind), store.CanonicalEnvironment(env), uint64(spans)
		in.seen = append(in.seen, h)
		return nil
	}); err != nil {
		return fail(err)
	}

	var p seenPair
	rows, err = s.pool.Query(ctx, `
		SELECT p.relation, a.schema_id, b.schema_id, a.service_name, b.service_name, a.environment, b.environment, sum(p.spans)::bigint, max(p.last_seen_at)
		FROM schema_pairs p JOIN schema_sightings a ON a.id = p.from_id JOIN schema_sightings b ON b.id = p.to_id
		WHERE b.organization_id = $1 AND p.hour >= $2 AND p.hour <= $3
		GROUP BY 1, 2, 3, 4, 5, 6, 7`, orgID, from, q.To)
	if err != nil {
		return fail(err)
	}
	if _, err := pgx.ForEachRow(rows, []any{&p.relation, &p.fromSchema, &p.toSchema, &p.fromService, &p.toService, &p.fromEnv, &p.toEnv, &spans, &p.last}, func() error {
		c := p
		c.fromEnv, c.toEnv, c.spans = store.CanonicalEnvironment(p.fromEnv), store.CanonicalEnvironment(p.toEnv), uint64(spans)
		in.pairs = append(in.pairs, c)
		return nil
	}); err != nil {
		return fail(err)
	}

	if in.decisions, err = s.decisions(ctx, orgID); err != nil {
		return fail(err)
	}
	return buildTopology(in), nil
}

// decisions are the answers about services that still exist.
func (s *Store) decisions(ctx context.Context, orgID uuid.UUID) ([]decision, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT d.schema_id, d.source_service, d.target_service, d.decision, d.decided_by, d.decided_at
		FROM schema_dependencies d
		JOIN services a ON a.organization_id = d.organization_id AND a.service_name = d.source_service
		JOIN services b ON b.organization_id = d.organization_id AND b.service_name = d.target_service
		WHERE d.organization_id = $1`, orgID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (d decision, err error) {
		err = r.Scan(&d.schema, &d.source, &d.target, &d.decision, &d.by, &d.at)
		return d, err
	})
}

// ConfirmedDependency is a pair of services a person said depend on each
// other, with the schemas they said it for.
type ConfirmedDependency struct {
	Source  string   `json:"source"`
	Target  string   `json:"target"`
	Schemas []string `json:"schemas"`
}

// ConfirmedDependencies are the confirmed pairs. inEnvironment keeps those
// seen on both sides in one of the environments; nil takes them all.
func (s *Store) ConfirmedDependencies(ctx context.Context, orgID uuid.UUID, inEnvironment func(env string) bool) ([]ConfirmedDependency, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT d.source_service, d.target_service, c.name,
		       ARRAY(SELECT DISTINCT environment FROM schema_sightings x WHERE x.schema_id = d.schema_id AND x.service_name = d.source_service AND x.span_kind IN ('producer', 'client')),
		       ARRAY(SELECT DISTINCT environment FROM schema_sightings x WHERE x.schema_id = d.schema_id AND x.service_name = d.target_service AND x.span_kind IN ('consumer', 'server'))
		FROM schema_dependencies d
		JOIN schemas c ON c.id = d.schema_id
		JOIN services a ON a.organization_id = d.organization_id AND a.service_name = d.source_service
		JOIN services b ON b.organization_id = d.organization_id AND b.service_name = d.target_service
		WHERE d.organization_id = $1 AND d.decision = 'confirmed'
		ORDER BY d.source_service, d.target_service, c.name`, orgID)
	if err != nil {
		return nil, fmt.Errorf("confirmed schema dependencies: %w", err)
	}
	defer rows.Close()
	canonical := func(envs []string) []string {
		for i := range envs {
			envs[i] = store.CanonicalEnvironment(envs[i])
		}
		return envs
	}
	var out []ConfirmedDependency
	for rows.Next() {
		var source, target, name string
		var sent, received []string
		if err := rows.Scan(&source, &target, &name, &sent, &received); err != nil {
			return nil, err
		}
		if inEnvironment != nil && !slices.ContainsFunc(shared(canonical(sent), canonical(received)), inEnvironment) {
			continue
		}
		if n := len(out); n > 0 && out[n-1].Source == source && out[n-1].Target == target {
			out[n-1].Schemas = append(out[n-1].Schemas, name)
			continue
		}
		out = append(out, ConfirmedDependency{Source: source, Target: target, Schemas: []string{name}})
	}
	return out, rows.Err()
}

// SliceSchemas are the schemas in the spans of each integration that selects
// part of its members' traffic.
func (s *Store) SliceSchemas(ctx context.Context, orgID uuid.UUID, inEnvironment func(env string) bool) (map[uuid.UUID]map[uuid.UUID]bool, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT DISTINCT i.integration_id, x.schema_id, x.environment
		FROM integration_schema_sightings i JOIN schema_sightings x
		  ON x.organization_id = i.organization_id AND x.attribute = i.attribute AND x.value = i.value
		 AND x.service_name = i.service_name AND x.span_kind = i.span_kind AND x.environment = i.environment
		WHERE i.organization_id = $1`, orgID)
	if err != nil {
		return nil, fmt.Errorf("slice schemas: %w", err)
	}
	out := map[uuid.UUID]map[uuid.UUID]bool{}
	var integration, schema uuid.UUID
	var env string
	_, err = pgx.ForEachRow(rows, []any{&integration, &schema, &env}, func() error {
		if inEnvironment != nil && !inEnvironment(store.CanonicalEnvironment(env)) {
			return nil
		}
		if out[integration] == nil {
			out[integration] = map[uuid.UUID]bool{}
		}
		out[integration][schema] = true
		return nil
	})
	return out, err
}

// DecideDependency stores what a person said about a dependency; an empty
// decision takes it back. ErrNotFound when source was never seen sending the
// schema or target never receiving it. Returns the schema's name.
func (s *Store) DecideDependency(ctx context.Context, orgID, schemaID uuid.UUID, source, target, decision, by string) (string, error) {
	if source == target || !slices.Contains([]string{"", DependencyConfirmed, DependencyDismissed}, decision) {
		return "", fmt.Errorf("%w: a decision is confirmed, dismissed or empty, between two services", ErrValidation)
	}
	var name string
	err := s.pool.QueryRow(ctx, `
		SELECT name FROM schemas c WHERE organization_id = $1 AND id = $2
		  AND EXISTS (SELECT 1 FROM schema_sightings x WHERE x.schema_id = c.id AND x.service_name = $3 AND x.span_kind IN ('producer', 'client'))
		  AND EXISTS (SELECT 1 FROM schema_sightings x WHERE x.schema_id = c.id AND x.service_name = $4 AND x.span_kind IN ('consumer', 'server'))`,
		orgID, schemaID, source, target).Scan(&name)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrNotFound
	}
	if err != nil {
		return "", fmt.Errorf("decide schema dependency: %w", err)
	}
	if decision == "" {
		_, err = s.pool.Exec(ctx, `
			DELETE FROM schema_dependencies
			WHERE organization_id = $1 AND schema_id = $2 AND source_service = $3 AND target_service = $4`, orgID, schemaID, source, target)
	} else {
		_, err = s.pool.Exec(ctx, `
			INSERT INTO schema_dependencies (organization_id, schema_id, source_service, target_service, decision, decided_by)
			VALUES ($1, $2, $3, $4, $5, $6)
			ON CONFLICT (organization_id, schema_id, source_service, target_service)
			DO UPDATE SET decision = EXCLUDED.decision, decided_by = EXCLUDED.decided_by, decided_at = now()`,
			orgID, schemaID, source, target, decision, by)
	}
	if err != nil {
		return "", fmt.Errorf("decide schema dependency: %w", err)
	}
	return name, nil
}
