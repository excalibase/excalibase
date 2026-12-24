package service

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

// EXC-1213: each guard on its own, so that none can be taken out unnoticed.

type identityRead struct {
	id    string
	found bool
	err   error
}

// identified answers the identity reads in order, repeating the last.
type identified struct {
	*inPlaceWorld
	reads []identityRead
}

func (c *identified) DatabaseIdentity(context.Context, *domain.DatabaseInstance) (string, bool, error) {
	read := c.reads[0]
	if len(c.reads) > 1 {
		c.reads = c.reads[1:]
	}
	return read.id, read.found, read.err
}

type alerts struct{ raised, closed, uncopiable, unopened []string }

func (a *alerts) CaptureDown(context.Context, string)             {}
func (a *alerts) CaptureRunning(context.Context, map[string]bool) {}

func (a *alerts) DatabaseUnopened(_ context.Context, id string) { a.unopened = append(a.unopened, id) }

func (a *alerts) DatabaseUncopiable(_ context.Context, id string) {
	a.uncopiable = append(a.uncopiable, id)
}

func (a *alerts) DatabaseUnverified(_ context.Context, id string) { a.raised = append(a.raised, id) }
func (a *alerts) DatabaseVerified(_ context.Context, id string)   { a.closed = append(a.closed, id) }

func guardRun(t *testing.T, project *domain.DatabaseInstance, replaceErrs []error, reads ...identityRead) (*inPlaceWorld, *alerts, string) {
	t.Helper()
	w, restorer := newInPlaceWorld(t, project)
	told := &alerts{}
	restorer.alerter = told
	w.replaceErrs = replaceErrs
	err := restorer.Restore(context.Background(), &identified{inPlaceWorld: w, reads: reads}, "proj-a", restoreAt())
	var outcome *InPlaceRestoreError
	if errors.As(err, &outcome) {
		return w, told, outcome.Public
	}
	if err != nil {
		t.Fatal(err)
	}
	return w, told, ""
}

func restoreSteps(w *inPlaceWorld, call string) int {
	n := 0
	for _, c := range w.calls {
		if c == call {
			n++
		}
	}
	return n
}

var (
	original = identityRead{id: "a", found: true}
	rebuilt  = identityRead{id: "b", found: true}
	noneLeft = identityRead{}
	unread   = identityRead{err: errRestoreCut}
	broke    = []error{errors.New("never became ready")}
)

func TestInPlaceGuard_ADifferentDatabaseUnderTheSameNameIsRolledBack(t *testing.T) {
	w, _, _ := guardRun(t, inPlaceProject(), broke, original, rebuilt)
	if restoreSteps(w, "replace") != 2 {
		t.Errorf("a replacement must be rolled back: %v", w.calls)
	}
}

func TestInPlaceGuard_AnIdentityThatCannotBeReadStopsTheRollback(t *testing.T) {
	w, told, said := guardRun(t, inPlaceProject(), broke, original, unread)
	if restoreSteps(w, "replace") != 1 || !strings.HasPrefix(said, RestoreUnverified) || len(told.raised) != 1 {
		t.Errorf("replaces %d, said %q, staff %v", restoreSteps(w, "replace"), said, told.raised)
	}
}

func TestInPlaceGuard_AnIdentityThatCannotBeReadFirstStartsNothing(t *testing.T) {
	w, _, said := guardRun(t, inPlaceProject(), nil, unread)
	if said != RestoreNotStarted || restoreSteps(w, "safety-backup")+restoreSteps(w, "replace") != 0 {
		t.Errorf("said %q, calls %v", said, w.calls)
	}
}

func TestInPlaceGuard_NoSafetyBackupOfADatabaseThatIsGone(t *testing.T) {
	w, told, _ := guardRun(t, inPlaceProject(), nil, noneLeft)
	if restoreSteps(w, "safety-backup") != 0 || restoreSteps(w, "replace") != 1 || len(told.closed) != 1 {
		t.Errorf("calls %v, closed %v", w.calls, told.closed)
	}
}

func stoppedProject() *domain.DatabaseInstance {
	p := inPlaceProject()
	p.Status, p.CurrentStep = string(domain.StatusRestoring), domain.RestoreStepRestoreStopped
	p.FailureReason = RestoreStoppedReason
	return p
}

// An earlier restore left the project stopped, but its database answers: it
// is backed up like any other, and a failure that touched nothing leaves the
// project as it was.
func TestInPlaceGuard_AStoppedProjectWhoseDatabaseAnswersIsBackedUpFirst(t *testing.T) {
	w, _, said := guardRun(t, stoppedProject(), []error{ErrDatabaseNotReplaced}, original)
	if restoreSteps(w, "safety-backup") != 1 || said != RestoreNotStarted {
		t.Fatalf("said %q, calls %v", said, w.calls)
	}
	row, _ := w.instances.FindByProjectID("proj-a")
	if row.Status != string(domain.StatusRestoring) || !strings.HasPrefix(row.FailureReason, RestoreStoppedReason) {
		t.Errorf("project %s (%q)", row.Status, row.FailureReason)
	}
}

func TestInPlaceGuard_AnUncheckedDatabaseStopsWithoutAdviceToRestore(t *testing.T) {
	w, told, said := guardRun(t, inPlaceProject(), []error{unverified(errRestoreCut)}, original)
	row, _ := w.instances.FindByProjectID("proj-a")
	if !strings.HasPrefix(said, RestoreUnverified) || !strings.Contains(row.FailureReason, "safety-1") || restoreSteps(w, "replace") != 1 || !slices.Equal(told.raised, []string{"proj-a"}) {
		t.Errorf("said %q, project %q, staff %v, calls %v", said, row.FailureReason, told.raised, w.calls)
	}
}

func TestInPlaceGuard_ATerminatingClusterIsNoDatabase(t *testing.T) {
	_, mock := inPlaceAdapter(t, "completed")
	now := metav1.Now()
	mock.CRDs[srcCluster].SetDeletionTimestamp(&now)
	if _, found, err := clusterIdentityOf(context.Background(), mock, k8s.CNPGClusterGVR, "org-src", "src-postgres"); found || err != nil {
		t.Errorf("found %v, %v", found, err)
	}
}

// secretFails is a cluster whose saved definition cannot be read or written.
type secretFails struct {
	*k8s.MockClient
	read, write error
}

func (s secretFails) GetSecret(ctx context.Context, ns, name string) (map[string][]byte, error) {
	if s.read != nil && name == "src-restore-template" {
		return nil, s.read
	}
	return s.MockClient.GetSecret(ctx, ns, name)
}

func (s secretFails) UpdateSecret(ctx context.Context, ns, name string, data map[string][]byte) error {
	if s.write != nil {
		return s.write
	}
	return s.MockClient.UpdateSecret(ctx, ns, name, data)
}

func TestInPlaceGuard_AnUnreadableSavedDefinitionReplacesNothing(t *testing.T) {
	adapter, mock := inPlaceAdapter(t, "completed")
	adapter.k8sClient = secretFails{MockClient: mock, read: errRestoreCut}
	err := adapter.ReplaceDatabase(context.Background(), backedUpSource(), map[string]interface{}{"targetImmediate": true})
	if !errors.Is(err, ErrDatabaseNotReplaced) || mock.CRDs[srcCluster] == nil || slices.Contains(mock.Calls, "DeleteCRD:"+srcCluster) {
		t.Errorf("got %v", err)
	}
}

// A saved definition is never deleted ahead of the one that replaces it, and
// a cluster on its way out does not make it stale.
func TestInPlaceGuard_TheSavedDefinitionIsNeverLost(t *testing.T) {
	for name, terminating := range map[string]bool{"running": false, "terminating": true} {
		t.Run(name, func(t *testing.T) {
			_, mock := inPlaceAdapter(t, "completed")
			mock.CRDs[srcCluster].SetUID(originalUID)
			inst := backedUpSource()
			if _, err := replacementTemplate(context.Background(), mock, k8s.CNPGClusterGVR, inst, "src-postgres"); err != nil {
				t.Fatal(err)
			}
			if terminating {
				now := metav1.Now()
				mock.CRDs[srcCluster].SetDeletionTimestamp(&now)
			}
			_, err := replacementTemplate(context.Background(), secretFails{MockClient: mock, write: errRestoreCut}, k8s.CNPGClusterGVR, inst, "src-postgres")
			// A cluster on its way out is rebuilt from what was saved: nothing is written.
			if terminating && err != nil {
				t.Errorf("a terminating cluster's definition was rewritten: %v", err)
			}
			if len(mock.Secrets["org-src/src-restore-template"][inPlaceTemplateKey]) == 0 {
				t.Error("the saved definition is gone")
			}
		})
	}
}

// liveContextDelete refuses a delete whose caller has gone.
type liveContextDelete struct{ *k8s.MockClient }

func (c liveContextDelete) DeleteCRD(ctx context.Context, gvr schema.GroupVersionResource, ns, name string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return c.MockClient.DeleteCRD(ctx, gvr, ns, name)
}

func TestInPlaceGuard_ADeleteUnderWayDoesNotStopWithItsCaller(t *testing.T) {
	adapter, mock := inPlaceAdapter(t, "completed")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err := deleteCluster(ctx, liveContextDelete{mock}, adapter.poller, k8s.CNPGClusterGVR, "org-src", "src-postgres")
	if err != nil || mock.CRDs[srcCluster] != nil {
		t.Errorf("got %v", err)
	}
}

// deleteUnanswered is a cluster that answers neither the delete nor the read after it.
type deleteUnanswered struct{ *k8s.MockClient }

func (deleteUnanswered) DeleteCRD(context.Context, schema.GroupVersionResource, string, string) error {
	return errRestoreCut
}

func (deleteUnanswered) CRDExists(context.Context, schema.GroupVersionResource, string, string) (bool, error) {
	return false, errRestoreCut
}

// "Not replaced" is said only of a database seen to be there.
func TestInPlaceGuard_AnUnreadableClusterAfterADeleteIsUnverified(t *testing.T) {
	adapter, mock := inPlaceAdapter(t, "completed")
	err := deleteCluster(context.Background(), deleteUnanswered{mock}, adapter.poller, k8s.CNPGClusterGVR, "org-src", "src-postgres")
	if !errors.Is(err, ErrDatabaseUnverified) || errors.Is(err, ErrDatabaseNotReplaced) {
		t.Errorf("got %v", err)
	}
}
