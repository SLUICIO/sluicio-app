// SPDX-License-Identifier: FSL-1.1-Apache-2.0

package schemas

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/sluicio/sluicio-app/services/cell-api/internal/xregistry"
)

const (
	// registryTick is how often the job looks for a registry that is due.
	registryTick = time.Minute
	// registrySyncLimit bounds one sync, so that a registry which answers
	// slowly does not keep the others waiting for good.
	registrySyncLimit = 10 * time.Minute
)

// RegistrySyncer keeps the catalogue in line with the organization's schema
// registries, one at a time: each at its own interval, and at once when
// somebody asks.
type RegistrySyncer struct {
	Store  *Store
	Client *xregistry.Client
	Org    uuid.UUID
	Log    *slog.Logger
	// Changed is told of each sync that changed the catalogue. May be nil.
	Changed func(ctx context.Context, reg Registry, res SyncResult)
	// Synced is told after each sync that succeeded. May be nil.
	Synced func()

	once  sync.Once
	kick  chan struct{}
	mu    sync.Mutex
	asked map[uuid.UUID]bool
	now   uuid.UUID
}

func (s *RegistrySyncer) init() {
	s.once.Do(func() { s.kick, s.asked = make(chan struct{}, 1), map[uuid.UUID]bool{} })
}

// Ask syncs a registry as soon as the job is free.
func (s *RegistrySyncer) Ask(id uuid.UUID) {
	if s == nil {
		return
	}
	s.init()
	s.mu.Lock()
	s.asked[id] = true
	s.mu.Unlock()
	select {
	case s.kick <- struct{}{}:
	default:
	}
}

// Syncing says whether a registry is being read or is waiting to be.
func (s *RegistrySyncer) Syncing(id uuid.UUID) bool {
	if s == nil {
		return false
	}
	s.init()
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.now == id || s.asked[id]
}

// Run syncs until ctx ends.
func (s *RegistrySyncer) Run(ctx context.Context) {
	s.init()
	t := time.NewTimer(45 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-s.kick:
		}
		s.Pass(ctx)
		t.Reset(registryTick)
	}
}

// Pass syncs every registry that is due or was asked for.
func (s *RegistrySyncer) Pass(ctx context.Context) {
	s.init()
	regs, err := s.Store.ListRegistries(ctx, s.Org)
	if err != nil {
		if ctx.Err() == nil {
			s.Log.Warn("schema registries could not be listed", "err", err)
		}
		return
	}
	known := map[uuid.UUID]bool{}
	for _, reg := range regs {
		known[reg.ID] = true
		if s.take(reg) {
			s.Sync(ctx, reg)
			s.mu.Lock()
			s.now = uuid.Nil
			s.mu.Unlock()
		}
	}
	s.mu.Lock()
	for id := range s.asked {
		if !known[id] {
			delete(s.asked, id)
		}
	}
	again := len(s.asked) > 0
	s.mu.Unlock()
	if again && ctx.Err() == nil {
		select {
		case s.kick <- struct{}{}:
		default:
		}
	}
}

func (s *RegistrySyncer) take(reg Registry) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	due := reg.LastAttemptAt == nil || time.Since(*reg.LastAttemptAt) >= time.Duration(reg.IntervalMinutes)*time.Minute
	// An uploaded document says the same every time.
	if reg.Source == RegistryUpload {
		due = reg.LastAttemptAt == nil && reg.DocumentSet
	}
	if !due && !s.asked[reg.ID] {
		return false
	}
	delete(s.asked, reg.ID)
	s.now = reg.ID
	return true
}

// Sync reads one registry and applies it.
func (s *RegistrySyncer) Sync(ctx context.Context, reg Registry) {
	s.init()
	ctx, cancel := context.WithTimeout(ctx, registrySyncLimit)
	defer cancel()
	at := time.Now().UTC()
	res, err := s.sync(ctx, reg, at)
	switch {
	case errors.Is(err, ErrRegistryChanged):
		// Saved while it was read; the save asked for another.
		return
	case err != nil:
		var read readError
		cause := "the catalogue could not be updated; the cell's log says why"
		if errors.As(err, &read) {
			cause = read.Error()
		}
		s.Log.Warn("schema registry sync failed", "registry", reg.Name, "err", err)
		fctx, done := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer done()
		if err := s.Store.FailRegistrySync(fctx, s.Org, reg.ID, at, cause); err != nil {
			s.Log.Warn("schema registry sync state could not be saved", "registry", reg.Name, "err", err)
		}
		return
	}
	s.Log.Info("schema registry synced", "registry", reg.Name, "schemas", res.Schemas, "added", res.Added,
		"changed", res.Changed, "removed", res.Removed, "collisions", res.CollisionCount, "problems", res.ProblemCount)
	if res.CatalogueChanged() && s.Changed != nil {
		s.Changed(ctx, reg, res)
	}
	if s.Synced != nil {
		s.Synced()
	}
}

// readError is about the registry, and so for whoever set it up to see.
type readError struct{ error }

func (e readError) Unwrap() error { return e.error }

func (s *RegistrySyncer) sync(ctx context.Context, reg Registry, at time.Time) (SyncResult, error) {
	var read xregistry.Read
	if reg.Source == RegistryUpload {
		doc, err := s.Store.RegistryDocument(ctx, s.Org, reg.ID)
		if err != nil {
			return SyncResult{}, err
		}
		if doc == nil {
			return SyncResult{}, readError{errors.New("there is no document: upload it again")}
		}
		if read, err = s.Client.ReadDocument(ctx, doc, reg.source()); err != nil {
			return SyncResult{}, readError{err}
		}
	} else {
		unchanged, err := s.Store.UnchangedVersions(ctx, reg.ID)
		if err != nil {
			return SyncResult{}, err
		}
		if read, err = s.Client.Read(ctx, reg.source(), unchanged); err != nil {
			return SyncResult{}, readError{err}
		}
	}
	return s.Store.ApplyRegistry(ctx, s.Org, reg, read, at)
}
