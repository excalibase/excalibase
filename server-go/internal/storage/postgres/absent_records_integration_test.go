//go:build integration

package postgres

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/storage"
)

// EXC-1375: the handlers answer 404 or 401 only for what the store says is not
// there, and 503 for any other error. This is what a real database says.
func TestAbsentRecordsAreSaidTheWayTheHandlersRead(t *testing.T) {
	s := testStore(t)
	ctx, now := context.Background(), time.Now()
	for name, id := range map[string]string{
		"unknown": "nobody", "empty": "", "not a uuid": "'; --", "huge": strings.Repeat("x", 100_000),
	} {
		t.Run(name, func(t *testing.T) {
			assertNoRowsSaid(ctx, t, s, id)
			assertNilForAbsent(ctx, t, s, id)
			assertSentinelSaid(ctx, t, s, id, now)
		})
	}
}

func assertNoRowsSaid(ctx context.Context, t *testing.T, s *Store, id string) {
	t.Helper()
	if _, err := s.FindOrgByID(ctx, id); !errors.Is(err, sql.ErrNoRows) {
		t.Errorf("org: %v", err)
	}
	if _, err := s.GetOrgMember(ctx, id, id); !errors.Is(err, sql.ErrNoRows) {
		t.Errorf("member: %v", err)
	}
	if _, err := s.GetProjectMember(ctx, id, id); !errors.Is(err, sql.ErrNoRows) || errors.Is(err, storage.ErrReadFailed) {
		t.Errorf("project member: %v", err)
	}
	if _, err := s.FindOrgBySlug(ctx, id); !errors.Is(err, sql.ErrNoRows) || errors.Is(err, storage.ErrReadFailed) {
		t.Errorf("org by slug: %v", err)
	}
}

func assertNilForAbsent(ctx context.Context, t *testing.T, s *Store, id string) {
	t.Helper()
	if inst, err := s.FindByProjectID(id); inst != nil || err != nil {
		t.Errorf("project: %v %v", inst, err)
	}
	if tok, err := s.FindByTokenHash(ctx, id); tok != nil || err != nil {
		t.Errorf("token: %v %v", tok, err)
	}
	if user, err := s.FindUserByID(ctx, id); user != nil || err != nil {
		t.Errorf("user: %v %v", user, err)
	}
}

func assertSentinelSaid(ctx context.Context, t *testing.T, s *Store, id string, now time.Time) {
	t.Helper()
	if _, err := s.FindPendingInviteByToken(ctx, id, now); !errors.Is(err, storage.ErrInviteInvalid) {
		t.Errorf("invite: %v", err)
	}
	for step, err := range secondStepReads(ctx, s, id, now) {
		if !errors.Is(err, storage.ErrStudioMFAChallengeInvalid) {
			t.Errorf("%s: %v", step, err)
		}
	}
}

func secondStepReads(ctx context.Context, s *Store, hash string, now time.Time) map[string]error {
	_, read := s.StudioMFAChallengeUser(ctx, hash, now)
	_, reserve := s.ReserveStudioMFAChallengeAttempt(ctx, hash, now, 5)
	_, spend := s.ConsumeStudioMFAChallenge(ctx, hash, now)
	return map[string]error{"challenge": read, "attempt": reserve, "spend": spend}
}
