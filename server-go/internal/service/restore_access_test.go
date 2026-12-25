package service

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

var revokedOn = time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)

type fakeRevocations struct {
	rows      []domain.RevokedAPIKey
	highest   int64
	readErr   error
	recordErr error
	recorded  []domain.RevokedAPIKey
	refusedTo []time.Time
}

func (f *fakeRevocations) APIKeyRevocations(context.Context, string) ([]domain.RevokedAPIKey, int64, error) {
	return f.rows, f.highest, f.readErr
}

func (f *fakeRevocations) StampRevokedAPIKey(_ context.Context, row domain.RevokedAPIKey, refusedTo time.Time) error {
	f.recorded, f.refusedTo = append(f.recorded, row), append(f.refusedTo, refusedTo)
	return f.recordErr
}

func oneRevoked() *fakeRevocations {
	return &fakeRevocations{rows: []domain.RevokedAPIKey{{ProjectID: rotProject, KeyID: 3, RevokedAt: revokedOn}}, highest: 7}
}

// accessHarness answers the revoke batch with answer and every other batch as done.
func accessHarness(t *testing.T, source KeyRevocations, answer string) (*rotationHarness, *domain.DatabaseInstance) {
	t.Helper()
	h := newRotationHarness(t)
	h.svc.SetKeyRevocations(source)
	h.kube.ExecAnswerStdin = func(stdin string) (string, error) {
		if strings.Contains(stdin, "auth.api_keys") {
			return answer, nil
		}
		return "", nil
	}
	inst, err := h.store.FindByProjectID(rotProject)
	if err != nil {
		t.Fatal(err)
	}
	return h, inst
}

func keyBatch(h *rotationHarness) string {
	for _, batch := range h.kube.ExecStdin {
		if strings.Contains(batch, "auth.api_keys") {
			return batch
		}
	}
	return ""
}

func TestReapplyAccessRevokesTheKeysOnRecord(t *testing.T) {
	source := oneRevoked()
	h, inst := accessHarness(t, source, "revoked:3\n7\n")

	if err := h.svc.ReapplyAccess(context.Background(), inst); err != nil {
		t.Fatalf("ReapplyAccess: %v", err)
	}
	batch := keyBatch(h)
	for _, want := range []string{"(3::bigint, '2026-12-20T10:00:00Z'::timestamptz)", "setval('auth.api_keys_id_seq', GREATEST(7,", "session_replication_role = replica"} {
		if !strings.Contains(batch, want) {
			t.Errorf("the batch lacks %q:\n%s", want, batch)
		}
	}
	// The passwords go back first, then the keys.
	if len(h.kube.ExecStdin) < 2 || !strings.Contains(h.kube.ExecStdin[0], "ALTER ROLE") {
		t.Errorf("batches %d", len(h.kube.ExecStdin))
	}
	// Its tokens are refused to now, and the time of the revoke stays: a later key given the same number is not
	// taken for this one by the next restore.
	if len(source.recorded) != 1 || source.recorded[0].KeyID != 3 || !source.recorded[0].RevokedAt.Equal(revokedOn) || !source.refusedTo[0].After(revokedOn) {
		t.Errorf("listed %+v to %v", source.recorded, source.refusedTo)
	}
}

func TestReapplyAccessListsOnlyTheKeysItChanged(t *testing.T) {
	source := oneRevoked()
	h, inst := accessHarness(t, source, "7\n")
	if err := h.svc.ReapplyAccess(context.Background(), inst); err != nil {
		t.Fatal(err)
	}
	if len(source.recorded) != 0 {
		t.Errorf("listed %+v", source.recorded)
	}
}

func TestReapplyAccessWithNothingOnRecordRunsNoKeyBatch(t *testing.T) {
	h, inst := accessHarness(t, &fakeRevocations{}, "")
	if err := h.svc.ReapplyAccess(context.Background(), inst); err != nil {
		t.Fatal(err)
	}
	if batch := keyBatch(h); batch != "" {
		t.Errorf("ran %s", batch)
	}
}

// A key only a copy's age condemns is on record from the time the copy was made.
func TestReapplyAccessListsACopysSourceKeyFromTheTimeOfTheCopy(t *testing.T) {
	source := &fakeRevocations{}
	h, inst := accessHarness(t, source, "revoked:2\n")
	inst.RestoredFromProjectID, inst.CreatedAt = "src", &domain.FlexTime{Time: revokedOn}
	if err := h.svc.ReapplyAccess(context.Background(), inst); err != nil {
		t.Fatal(err)
	}
	if len(source.recorded) != 1 || !source.recorded[0].RevokedAt.Equal(revokedOn) {
		t.Errorf("listed %+v", source.recorded)
	}
}

// A copy's database can be restored to a moment at which it still held its source's keys.
func TestReapplyAccessOnARestoredCopyRevokesKeysOlderThanTheCopy(t *testing.T) {
	h, inst := accessHarness(t, &fakeRevocations{}, "")
	inst.RestoredFromProjectID = "src"
	inst.CreatedAt = &domain.FlexTime{Time: revokedOn}
	if err := h.svc.ReapplyAccess(context.Background(), inst); err != nil {
		t.Fatal(err)
	}
	if batch := keyBatch(h); !strings.Contains(batch, "created_at < '2026-12-20T10:00:00Z'::timestamptz") {
		t.Errorf("batch %s", batch)
	}
}

func TestReapplyAccessFailsWhenTheRecordCannotBeApplied(t *testing.T) {
	down := errors.New("down")
	for name, prepare := range map[string]func(*rotationHarness, *fakeRevocations){
		"no record wired":  func(h *rotationHarness, _ *fakeRevocations) { h.svc.SetKeyRevocations(nil) },
		"no database name": nil,
		"unreadable":       func(_ *rotationHarness, f *fakeRevocations) { f.readErr = down },
		"list not written": func(_ *rotationHarness, f *fakeRevocations) { f.recordErr = down },
		"batch refused": func(h *rotationHarness, _ *fakeRevocations) {
			h.kube.ExecAnswerStdin = func(stdin string) (string, error) {
				if strings.Contains(stdin, "auth.api_keys") {
					return "", down
				}
				return "", nil
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			source := oneRevoked()
			h, inst := accessHarness(t, source, "revoked:3\n")
			if prepare == nil {
				inst.DatabaseName = ""
			} else {
				prepare(h, source)
			}
			if err := h.svc.ReapplyAccess(context.Background(), inst); err == nil {
				t.Fatal("want an error")
			}
		})
	}
}

// Preview logins that could not be dropped are locked already; the keys are still put right.
func TestReapplyAccessAppliesTheKeysWhenAPreviewLoginCouldNotBeDropped(t *testing.T) {
	source := oneRevoked()
	h, inst := accessHarness(t, source, "revoked:3\n")
	h.svc.k8sClient = purgeFailingKube{h.kube}
	err := h.svc.ReapplyAccess(context.Background(), inst)
	if !errors.Is(err, ErrPreviewLoginPurge) {
		t.Fatalf("got %v", err)
	}
	if keyBatch(h) == "" || len(source.recorded) != 1 {
		t.Errorf("keys not applied: %+v", source.recorded)
	}
}

// The record is read before anything is touched: one that cannot be read refuses the restore there.
func TestHoldForInPlaceRestoreRefusesWhenTheRecordCannotBeRead(t *testing.T) {
	source := &fakeRevocations{readErr: errors.New("down")}
	h, _ := accessHarness(t, source, "")
	_, _, err := h.svc.HoldForInPlaceRestore(context.Background(), rotProject)
	var public *InPlaceRestoreError
	if !errors.As(err, &public) || public.Public != RestoreNotStarted {
		t.Fatalf("got %v", err)
	}
	source.readErr = nil
	_, release, err := h.svc.HoldForInPlaceRestore(context.Background(), rotProject)
	if err != nil {
		t.Fatalf("the refused try kept the project: %v", err)
	}
	release()
}

func TestReapplyAccessUsesWhatWasReadBeforeTheDatabaseWasReplaced(t *testing.T) {
	source := oneRevoked()
	h, inst := accessHarness(t, source, "")
	_, release, err := h.svc.HoldForInPlaceRestore(context.Background(), rotProject)
	if err != nil {
		t.Fatal(err)
	}
	// A revoke made while the restore runs is picked up as well.
	source.rows = append(source.rows, domain.RevokedAPIKey{ProjectID: rotProject, KeyID: 9, RevokedAt: revokedOn})
	if err := h.svc.ReapplyAccess(context.Background(), inst); err != nil {
		t.Fatal(err)
	}
	if batch := keyBatch(h); !strings.Contains(batch, "(3::bigint") || !strings.Contains(batch, "(9::bigint") {
		t.Errorf("batch %s", batch)
	}
	// The record stops answering after the database is gone: what was read is applied.
	source.readErr, source.rows, h.kube.ExecStdin = errors.New("down"), nil, nil
	if err := h.svc.ReapplyAccess(context.Background(), inst); err != nil {
		t.Fatalf("with the record down: %v", err)
	}
	if batch := keyBatch(h); !strings.Contains(batch, "(3::bigint") || !strings.Contains(batch, "GREATEST(7,") {
		t.Errorf("batch %s", batch)
	}
	release()
	if err := h.svc.ReapplyAccess(context.Background(), inst); err == nil {
		t.Fatal("what one restore read served after it ended")
	}
}
