package handler

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/revokedkeys"
	"github.com/excalibase/provisioning-poc/internal/sdkkeys"
)

// fakeRevokeLedger keeps pending SDK key revokes the way the Postgres ledger does.
type fakeRevokeLedger struct {
	mu        sync.Mutex
	due       []domain.SDKKeyMade
	claimErr  error
	forgotten []domain.SDKKeyMade
	delayed   []domain.SDKKeyMade
}

func (l *fakeRevokeLedger) ClaimSDKKeyRevokes(_ context.Context, _ time.Time, limit int) ([]domain.SDKKeyMade, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.claimErr != nil {
		return nil, l.claimErr
	}
	claimed := l.due[:min(limit, len(l.due))]
	l.due = l.due[len(claimed):]
	return claimed, nil
}

func (l *fakeRevokeLedger) DelaySDKKeyRevoke(_ context.Context, made domain.SDKKeyMade, _ time.Time) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.delayed = append(l.delayed, made)
	return nil
}

func (l *fakeRevokeLedger) ForgetRevokedSDKKey(_ context.Context, made domain.SDKKeyMade) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.forgotten = append(l.forgotten, made)
	return nil
}

// keyedRevoker fails the revoke of the keys named in fail.
type keyedRevoker struct {
	fail    map[int64]error
	revoked []int64
}

func (k *keyedRevoker) Revoke(_ context.Context, _, _ string, keyID int64) error {
	if err := k.fail[keyID]; err != nil {
		return err
	}
	k.revoked = append(k.revoked, keyID)
	return nil
}

func sdkKey(id int64) domain.SDKKeyMade {
	return domain.SDKKeyMade{ProjectID: "proj-a", OrgSlug: "acme", KeyID: id, CreatedBy: "u"}
}

// A key leaves the ledger only once auth revoked it or its project is gone;
// anything else waits for the next try.
func TestSDKKeyRevokes_ForgetsAKeyOnlyOnceAuthRevokedIt(t *testing.T) {
	gone := &sdkkeys.RefusedError{Status: http.StatusNotFound, Message: "not found"}
	for name, tc := range map[string]struct {
		keys      SDKKeyRevoker
		forgotten bool
	}{
		"revoked":         {&keyedRevoker{}, true},
		"project deleted": {&keyedRevoker{fail: map[int64]error{7: gone}}, true},
		"auth down":       {&keyedRevoker{fail: map[int64]error{7: sdkkeys.ErrAuthUnavailable}}, false},
		"auth refused":    {&keyedRevoker{fail: map[int64]error{7: &sdkkeys.RefusedError{Status: http.StatusForbidden}}}, false},
		"no auth service": {nil, false},
	} {
		t.Run(name, func(t *testing.T) {
			ledger := &fakeRevokeLedger{}
			revoked := NewSDKKeyRevokes(tc.keys, ledger, noProjects{}, &memoryAudit{}).Revoke(context.Background(), sdkKey(7))
			if revoked != tc.forgotten || (len(ledger.forgotten) == 1) != tc.forgotten || (len(ledger.delayed) == 1) == tc.forgotten {
				t.Fatalf("revoked=%v forgotten=%v delayed=%v", revoked, ledger.forgotten, ledger.delayed)
			}
		})
	}
}

// The sweep retries every key still pending: revoked ones leave the ledger,
// failed ones wait longer.
func TestSDKKeyRevokes_SweepRetriesWhatIsPending(t *testing.T) {
	ledger := &fakeRevokeLedger{due: []domain.SDKKeyMade{sdkKey(1), sdkKey(2), sdkKey(3)}}
	keys := &keyedRevoker{fail: map[int64]error{2: sdkkeys.ErrAuthUnavailable}}
	revoked, failed, err := NewSDKKeyRevokes(keys, ledger, noProjects{}, &memoryAudit{}).Sweep(context.Background())
	if err != nil || revoked != 2 || failed != 1 {
		t.Fatalf("sweep: revoked %d, failed %d, err %v", revoked, failed, err)
	}
	if len(ledger.forgotten) != 2 || len(ledger.delayed) != 1 || ledger.delayed[0].KeyID != 2 {
		t.Fatalf("forgotten %v, delayed %v", ledger.forgotten, ledger.delayed)
	}
}

func TestSDKKeyRevokes_SweepSaysWhenTheLedgerFails(t *testing.T) {
	ledger := &fakeRevokeLedger{claimErr: errors.New("db down")}
	if _, _, err := NewSDKKeyRevokes(&keyedRevoker{}, ledger, noProjects{}, &memoryAudit{}).Sweep(context.Background()); err == nil {
		t.Fatal("a sweep that could not read the ledger reported nothing")
	}
}

// Run sweeps until its context ends.
func TestSDKKeyRevokes_RunSweepsUntilStopped(t *testing.T) {
	ledger := &fakeRevokeLedger{due: []domain.SDKKeyMade{sdkKey(1)}}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		NewSDKKeyRevokes(&keyedRevoker{}, ledger, noProjects{}, &memoryAudit{}).Run(ctx, time.Millisecond)
		close(done)
	}()
	deadline := time.Now().Add(5 * time.Second)
	for {
		ledger.mu.Lock()
		forgotten := len(ledger.forgotten)
		ledger.mu.Unlock()
		if forgotten == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the sweep never ran")
		}
		time.Sleep(time.Millisecond)
	}
	cancel()
	<-done
}

// noProjects answers that no project is left.
type noProjects struct{}

func (noProjects) FindByProjectID(string) (*domain.DatabaseInstance, error) { return nil, nil }

// oneProject answers one project in a state, or an error.
type oneProject struct {
	status string
	err    error
}

func (p oneProject) FindByProjectID(id string) (*domain.DatabaseInstance, error) {
	if p.err != nil {
		return nil, p.err
	}
	return &domain.DatabaseInstance{ProjectID: id, Status: p.status}, nil
}

// EXC-1292: auth answers "not found" for a project it may not serve just now, and "unavailable" for a paused one.
// Neither says anything about the key: the revoke is kept, listed, and made once the project is served again.
func TestSDKKeyRevokes_KeepsARevokeOfAProjectThatIsNotServedJustNow(t *testing.T) {
	for name, tc := range map[string]struct {
		projects ProjectFinder
		answer   error
	}{
		"restoring":            {oneProject{status: string(domain.StatusRestoring)}, &sdkkeys.RefusedError{Status: http.StatusNotFound}},
		"paused":               {oneProject{status: string(domain.StatusPaused)}, sdkkeys.ErrAuthUnavailable},
		"project not readable": {oneProject{err: errors.New("down")}, &sdkkeys.RefusedError{Status: http.StatusNotFound}},
	} {
		t.Run(name, func(t *testing.T) {
			auth := &fakeSDKKeys{revokeErr: tc.answer}
			list := revokedkeys.New(&listStore{}, time.Hour)
			ledger, audit := &fakeRevokeLedger{}, &memoryAudit{}
			revokes := NewSDKKeyRevokes(revokedkeys.Recording(auth, list), ledger, tc.projects, audit)
			before := time.Now().Add(-time.Minute)

			if revokes.Revoke(context.Background(), sdkKey(7)) || len(ledger.forgotten) != 0 || len(ledger.delayed) != 1 {
				t.Fatalf("the revoke was dropped: forgotten %v, delayed %v", ledger.forgotten, ledger.delayed)
			}
			if !list.Revoked("proj-a", 7, before) || len(audit.entries) != 0 {
				t.Fatalf("listed %v, audit %v", list.Revoked("proj-a", 7, before), audit.entries)
			}
			auth.revokeErr = nil
			if !revokes.Revoke(context.Background(), sdkKey(7)) || len(ledger.forgotten) != 1 {
				t.Fatal("not made once the project was served again")
			}
		})
	}
}

// An automatic revoke is in the audit log like one made in Studio: a second record a restore reads.
func TestSDKKeyRevokes_WritesAnAuditEntry(t *testing.T) {
	audit := &memoryAudit{}
	NewSDKKeyRevokes(&keyedRevoker{}, &fakeRevokeLedger{}, noProjects{}, audit).Revoke(context.Background(), sdkKey(7))
	if len(audit.entries) != 1 {
		t.Fatalf("entries %+v", audit.entries)
	}
	got := audit.entries[0]
	if got.Action != auditActionSDKKeyRevoke || got.Resource != auditResourceSDKKey || got.ResourceID != "proj-a" || !strings.Contains(got.Details, `"keyId":7`) {
		t.Fatalf("entry %+v", got)
	}
}

// listStore keeps the revoked list's rows, so a removal shows.
type listStore struct{ revokedRows }

func (s *listStore) RecordRevokedAPIKey(_ context.Context, row domain.RevokedAPIKey) (bool, error) {
	added := len(s.rows) == 0
	s.rows = []domain.RevokedAPIKey{row}
	return added, nil
}

func (s *listStore) RemoveRevokedAPIKey(context.Context, domain.RevokedAPIKey) error {
	s.rows = nil
	return nil
}
