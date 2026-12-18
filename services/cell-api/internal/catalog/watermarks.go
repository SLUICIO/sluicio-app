// SPDX-License-Identifier: FSL-1.1-Apache-2.0

package catalog

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
)

// The passes whose watermarks are kept (background_watermarks.pass).
const (
	markDiscovery     = "discovery"
	markFullDiscovery = "discovery_full"
	markAttrs         = "attributes"
	markFacets        = "facets"
	// markEnvironments is followed by the environment attribute the
	// service environments were read with ("" for the standard ones).
	markEnvironments = "environments:"
	// "facets_full" was the six-hourly full facet pass's mark; a row left
	// by an older version is read by nothing.
)

// WatermarkStore keeps how far each background pass has read, so a
// restarted cell-api carries on instead of starting with full passes.
type WatermarkStore interface {
	LoadWatermarks(ctx context.Context, orgID uuid.UUID) (map[string]time.Time, error)
	SaveWatermark(ctx context.Context, orgID uuid.UUID, pass string, at time.Time) error
}

// LoadWatermarks returns the organization's pass watermarks.
func (s *Store) LoadWatermarks(ctx context.Context, orgID uuid.UUID) (map[string]time.Time, error) {
	rows, err := s.pool.Query(ctx, `SELECT pass, read_until FROM background_watermarks WHERE organization_id = $1`, orgID)
	if err != nil {
		return nil, fmt.Errorf("load watermarks: %w", err)
	}
	defer rows.Close()
	out := map[string]time.Time{}
	for rows.Next() {
		var pass string
		var at time.Time
		if err := rows.Scan(&pass, &at); err != nil {
			return nil, err
		}
		out[pass] = at.UTC()
	}
	return out, rows.Err()
}

// SaveWatermark records that pass has read up to at.
func (s *Store) SaveWatermark(ctx context.Context, orgID uuid.UUID, pass string, at time.Time) error {
	_, err := s.pool.Exec(ctx, `
		INSERT INTO background_watermarks (organization_id, pass, read_until, updated_at)
		VALUES ($1, $2, $3, now())
		ON CONFLICT (organization_id, pass) DO UPDATE SET read_until = EXCLUDED.read_until, updated_at = now()`,
		orgID, pass, at)
	if err != nil {
		return fmt.Errorf("save watermark %s: %w", pass, err)
	}
	return nil
}

// marks loads the stored watermarks into the reconciler once, before its
// first pass. Without a store, or when the load fails, the passes start
// full, as they did before the marks were kept.
type marks struct {
	once sync.Once
}

func (r *Reconciler) loadMarks(ctx context.Context) {
	r.marks.once.Do(func() {
		if r.Watermarks == nil {
			return
		}
		m, err := r.Watermarks.LoadWatermarks(ctx, r.orgID)
		if err != nil {
			r.logger.Warn("load background watermarks failed; passes start full", "err", err)
			return
		}
		r.mu.Lock()
		r.lastDiscovery, r.lastFullDiscovery = m[markDiscovery], m[markFullDiscovery]
		var latest time.Time
		for pass, at := range m {
			if key, ok := strings.CutPrefix(pass, markEnvironments); ok && at.After(latest) {
				r.environmentKey, latest = &key, at
			}
		}
		r.mu.Unlock()
		r.slowMu.Lock()
		r.lastAttrPass = m[markAttrs]
		r.lastFacetPass = m[markFacets]
		r.slowMu.Unlock()
	})
}

// saveEnvironmentKey records which environment attribute the service
// environments were read with. The newest mark is the current one, so going
// back to an earlier attribute counts as a change too.
func (r *Reconciler) saveEnvironmentKey(ctx context.Context, key string, at time.Time) {
	r.saveMark(ctx, markEnvironments+key, at)
}

// saveMark records a pass's watermark. Best-effort: a failure costs one
// full pass after the next restart, nothing more.
func (r *Reconciler) saveMark(ctx context.Context, pass string, at time.Time) {
	if r.Watermarks == nil {
		return
	}
	if err := r.Watermarks.SaveWatermark(ctx, r.orgID, pass, at); err != nil {
		r.logger.Warn("save background watermark failed", "pass", pass, "err", err)
	}
}
