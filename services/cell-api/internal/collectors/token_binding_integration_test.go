// SPDX-License-Identifier: FSL-1.1-Apache-2.0
//go:build integration

package collectors_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sluicio/sluicio-app/services/cell-api/internal/collectors"
)

// A collector moves only to a newer token of its team, or once its token
// is revoked: an older token cannot connect as it and be sent its
// configuration, and rotating (new token, move, revoke the old) works.
// Every move is reported.
func TestCollectorMovesOnlyToANewerToken(t *testing.T) {
	pool, ctx := newDB(t)
	org := seedOrg(t, ctx, pool, "acme")
	team := seedTeam(t, ctx, pool, org, "a")
	s := collectors.New(pool, newKeys(t))
	var moves []collectors.TokenMove
	s.OnTokenMoved = func(_ context.Context, m collectors.TokenMove) { moves = append(moves, m) }

	_, older, _ := s.CreateToken(ctx, org, team, "older", nil)
	time.Sleep(5 * time.Millisecond)
	_, current, _ := s.CreateToken(ctx, org, team, "current", nil)
	time.Sleep(5 * time.Millisecond)
	uid := uuid.NewString()
	observe := func(tok uuid.UUID) (uuid.UUID, error) {
		id, _, err := s.Observe(ctx, collectors.Observation{OrgID: org, GroupID: team, TokenID: tok, InstanceUID: uid, Transport: "websocket"})
		return id, err
	}
	id, err := observe(current.ID)
	if err != nil {
		t.Fatal(err)
	}
	// An older valid token cannot take it over.
	if _, err := observe(older.ID); !errors.Is(err, collectors.ErrClaimedByAnotherToken) {
		t.Fatalf("an older token took the collector over: %v", err)
	}
	// Regenerating keeps the token's id: the collector stays.
	if _, _, err := s.RegenerateToken(ctx, org, team, current.ID); err != nil {
		t.Fatal(err)
	}
	if again, err := observe(current.ID); err != nil || again != id {
		t.Fatalf("a regenerated token lost its collector: %v", err)
	}
	if len(moves) != 0 {
		t.Fatalf("moves reported without a move: %v", moves)
	}
	// Rotating: a newer token takes it while the old one is still valid.
	_, newer, _ := s.CreateToken(ctx, org, team, "newer", nil)
	if moved, err := observe(newer.ID); err != nil || moved != id {
		t.Fatalf("rotation to a newer token: %v", err)
	}
	if len(moves) != 1 || moves[0].From != current.ID || moves[0].To != newer.ID || moves[0].CollectorID != id {
		t.Fatalf("move reported: %+v", moves)
	}
	// Back to an older token only once the newer one is revoked.
	if _, err := observe(current.ID); !errors.Is(err, collectors.ErrClaimedByAnotherToken) {
		t.Fatalf("moved back to an older token: %v", err)
	}
	if err := s.RevokeToken(ctx, org, team, newer.ID); err != nil {
		t.Fatal(err)
	}
	if back, err := observe(current.ID); err != nil || back != id {
		t.Fatalf("after revoking the newer token: %v", err)
	}
}
