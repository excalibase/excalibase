package service

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
)

// EXC-1395: an opening that comes late, beside the removal of the same database, loses no confirmed row.

// server answers truthfully whether it takes writes, and lets a test stand between a batch and its effect.
type server struct {
	next   PodStreamer
	mu     sync.Mutex
	open   bool
	silent bool
	on     func(batch string) error
}

func opensWrites(batch string) bool { return strings.Contains(batch, "read_only = OFF") }

func (s *server) StreamExecInPod(ctx context.Context, ns, pod, container string, cmd []string, in io.Reader, out io.Writer) error {
	raw, err := io.ReadAll(in)
	if err != nil {
		return err
	}
	batch := string(raw)
	if s.on != nil {
		if err := s.on(batch); err != nil {
			return err
		}
	}
	if strings.HasPrefix(batch, mysqlHeldClosedSQL) {
		return answerWithEndRow(cmd, strings.NewReader(batch), out, s.answerHeld)
	}
	err = s.next.StreamExecInPod(ctx, ns, pod, container, cmd, strings.NewReader(batch), out)
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case err != nil:
	case opensWrites(batch):
		s.open = true
	case strings.Contains(batch, "super_read_only = ON"), strings.Contains(batch, "offline_mode = ON"):
		s.open = false
	}
	return err
}

func (s *server) answerHeld(_ io.Reader, out io.Writer) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.silent {
		return errInjectedStop
	}
	_, err := io.WriteString(out, map[bool]string{true: "0\n", false: "1\n"}[s.open])
	return err
}

// newServerWorld is realWorld on a database that answers for itself.
func newServerWorld(t *testing.T, copies int64) (openedLab, *realWorld, *server) {
	t.Helper()
	o, w := newRealWorld(t, copies)
	s := &server{next: w.lab.adapter.streamer, open: true}
	w.lab.adapter.SetPodStreamer(s)
	return o, w, s
}

func requireNotRemoved(t *testing.T, w *realWorld, err error) {
	t.Helper()
	left := w.lab.mock.CRDs[sourceClusterKey]
	if w.made != 1 || left == nil || left.GetUID() != "cluster-1" || !errors.Is(err, errDatabaseNotShut) {
		t.Fatalf("a database that took writes was removed, answer %v", err)
	}
}

// goingKube keeps a deleted cluster, marked as going, until released: an API server does so while the operator's
// finalizer is on it.
type goingKube struct {
	k8s.KubeClient
	mock  *k8s.MockClient
	going func()
}

func (g *goingKube) DeleteCRDUnchanged(ctx context.Context, gvr schema.GroupVersionResource, ns string, o *unstructured.Unstructured) error {
	held := g.mock.CRDs[sourceClusterKey].DeepCopy()
	if err := g.KubeClient.DeleteCRDUnchanged(ctx, gvr, ns, o); err != nil {
		return err
	}
	now := metav1.Now()
	held.SetDeletionTimestamp(&now)
	held.SetFinalizers([]string{"operator"})
	g.mock.CRDs[sourceClusterKey] = held
	g.going()
	delete(g.mock.CRDs, sourceClusterKey)
	return nil
}

func TestAClusterBeingRemovedIsNotOpened(t *testing.T) {
	for _, copies := range []int64{1, 3} {
		t.Run(fmt.Sprintf("copies %d", copies), func(t *testing.T) {
			o, w, s := newServerWorld(t, copies)
			opened := false
			useKube(w.lab, &goingKube{KubeClient: w.kube, mock: w.lab.mock, going: func() {
				w.otherCopy(o)
				opened = s.open
			}})
			_ = w.run(o)
			if w.reopened == 0 || opened {
				t.Fatalf("the pass came %d times and opened %v", w.reopened, opened)
			}
		})
	}
}

// The cluster is deleted after the opener read it and before it wrote its mark.
func TestAClusterDeletedUnderAnOpenerIsNotOpened(t *testing.T) {
	_, w, s := newServerWorld(t, 3)
	if err := w.StopWrites(context.Background(), nil); err != nil {
		t.Fatal(err)
	}
	reads := 0
	w.kube.before = func(call string) {
		if call != "exists mysqlclusters" {
			return
		}
		if reads++; reads == 2 {
			going := w.lab.mock.CRDs[sourceClusterKey].DeepCopy()
			now := metav1.Now()
			going.SetDeletionTimestamp(&now)
			w.lab.mock.CRDs[sourceClusterKey] = going
		}
	}
	if err := w.ResumeWrites(context.Background(), nil); err != nil || reads < 2 || s.open {
		t.Fatalf("reads %d, opened %v, answer %v", reads, s.open, err)
	}
}

// slowOpener is a run that lost its lease and lets writes in on its way out, held at its opening statement while
// a second restore closes the same database. It answers with the opener's end.
func slowOpener(t *testing.T, w *realWorld, s *server, answer error) (land func(), done chan error) {
	t.Helper()
	if err := w.StopWrites(context.Background(), nil); err != nil {
		t.Fatal(err)
	}
	busy, goOn := make(chan struct{}), make(chan struct{})
	var first sync.Once
	s.on = func(batch string) error {
		mine := false
		if opensWrites(batch) {
			first.Do(func() { mine = true })
		}
		if !mine {
			return nil
		}
		close(busy)
		<-goOn
		return answer
	}
	done = make(chan error, 1)
	go func() { done <- w.ResumeWrites(context.Background(), nil) }()
	<-busy
	return func() { close(goOn) }, done
}

// anOldOpening makes the opening one that began long ago, as one that outlived its limit.
func anOldOpening(w *realWorld) {
	w.lab.mock.CRDs[sourceClusterKey] = k8s.WithWritesReopening(w.lab.mock.CRDs[sourceClusterKey], "old")
}

// An opening under way may land at any moment, so a second restore waits for its end before it closes the database.
func TestARestoreWaitsForAnOpeningUnderWay(t *testing.T) {
	for _, copies := range []int64{1, 3} {
		t.Run(fmt.Sprintf("copies %d", copies), func(t *testing.T) {
			o, w, s := newServerWorld(t, copies)
			land, done := slowOpener(t, w, s, nil)
			waits := 0
			o.restorer.after = func(time.Duration) <-chan time.Time {
				if waits++; waits == 3 {
					land()
					if err := <-done; err != nil || !s.open || restoreSteps(o.inPlaceWorld, "safety-backup") != 0 {
						t.Errorf("the opening ended with %v, open %v", err, s.open)
					}
				}
				return immediately(0)
			}
			if err := w.run(o); err != nil || waits != 3 || w.removals() != 1 {
				t.Fatalf("waited %d times, removed %d, answer %v", waits, w.removals(), err)
			}
			requireRunning(t, o)
		})
	}
}

// A pass whose opening fails tries again every minute, so a young mark is nearly always there: it must not keep the
// customer from restoring.
func TestAnOpeningThatKeepsFailingDoesNotStopARestore(t *testing.T) {
	o, w, _ := newServerWorld(t, 3)
	began := time.Now()
	mark := func() {
		w.lab.mock.CRDs[sourceClusterKey] = k8s.WithWritesReopening(w.lab.mock.CRDs[sourceClusterKey], strconv.FormatInt(began.UnixNano(), 36))
	}
	mark()
	o.restorer.after = func(d time.Duration) <-chan time.Time {
		began = began.Add(-d)
		mark()
		return immediately(d)
	}
	if err := w.run(o); err != nil || w.removals() != 1 {
		t.Fatalf("removed %d, answer %v", w.removals(), err)
	}
	requireRunning(t, o)
}

// An opening that never ends: the wait does, nothing was closed, and the restore says it did not start.
func TestTheWaitForAnOpeningEnds(t *testing.T) {
	o, w, _ := newServerWorld(t, 3)
	w.lab.mock.CRDs[sourceClusterKey] = k8s.WithWritesReopening(w.lab.mock.CRDs[sourceClusterKey], newStopRun())
	waited := time.Duration(0)
	o.restorer.after = func(d time.Duration) <-chan time.Time { waited += d; return immediately(d) }
	err := w.run(o)
	var said *InPlaceRestoreError
	if !errors.As(err, &said) || said.Public != RestoreNotStarted || !errors.Is(err, ErrNothingClosed) {
		t.Fatalf("answer %v", err)
	}
	if w.made != 1 || w.removals() != 0 || writesStoppedOn(stopRowOf(t, o.inPlaceWorld)) || waited < openingUnderWay || waited > 2*openingUnderWay {
		t.Fatalf("made %d, removed %d, waited %s", w.made, w.removals(), waited)
	}
}

// Its try fails, so it hands the cluster back to the operator, which makes the primary writable.
func TestADatabaseHandedBackByAnEarlierRunIsNotRemoved(t *testing.T) {
	for _, copies := range []int64{1, 3} {
		t.Run(fmt.Sprintf("copies %d", copies), func(t *testing.T) {
			o, w, s := newServerWorld(t, copies)
			land, done := slowOpener(t, w, s, errInjectedStop)
			anOldOpening(w)
			w.onBackup = func() { land(); <-done }
			requireNotRemoved(t, w, w.run(o))
		})
	}
}

// Its try lands after the second restore closed the database, and its last cluster write only after that one
// would have removed it: only the database itself can say so.
func TestADatabaseOpenedByAnEarlierRunIsNotRemoved(t *testing.T) {
	for _, copies := range []int64{1, 3} {
		t.Run(fmt.Sprintf("copies %d", copies), func(t *testing.T) {
			o, w, s := newServerWorld(t, copies)
			land, done := slowOpener(t, w, s, nil)
			anOldOpening(w)
			landed, last, wait := make(chan struct{}), make(chan struct{}), false
			w.kube.before = func(call string) {
				if wait && call == "exists mysqlclusters" {
					wait = false
					close(landed)
					<-last
				}
			}
			w.onBackup = func() { wait = true; land(); <-landed }
			err := w.run(o)
			requireNotRemoved(t, w, err)
			close(last)
			<-done
		})
	}
}

// A broken database is what restores are for: no answer does not keep it from being replaced.
func TestADatabaseThatDoesNotAnswerIsReplaced(t *testing.T) {
	o, w, s := newServerWorld(t, 3)
	s.silent = true
	if err := w.run(o); err != nil || w.removals() != 1 {
		t.Fatalf("removed %d times, answer %v", w.removals(), err)
	}
	requireRunning(t, o)
}

// ageOpening makes the opening's mark older by what a wait of d would.
func ageOpening(t *testing.T, w *realWorld, d time.Duration) {
	t.Helper()
	const key = "excalibase.io/writes-reopening"
	c := w.lab.mock.CRDs[sourceClusterKey]
	if c == nil || c.GetAnnotations()[key] == "" {
		return
	}
	began, err := strconv.ParseInt(c.GetAnnotations()[key], 36, 64)
	if err != nil {
		t.Fatal(err)
	}
	w.lab.mock.CRDs[sourceClusterKey] = k8s.WithWritesReopening(c, strconv.FormatInt(began-int64(d), 36))
}

// stoppedByAnEarlierRestore leaves the project as a restore whose database could not be opened does.
func stoppedByAnEarlierRestore(t *testing.T, o openedLab, w *realWorld) {
	t.Helper()
	if err := w.StopWrites(context.Background(), nil); err != nil {
		t.Fatal(err)
	}
	row := stopRowOf(t, o.inPlaceWorld)
	row.Status, row.CurrentStep = string(domain.StatusRestoring), domain.RestoreStepRestoreStopped
	row.FailureReason = RestoreWritesStillStopped
	var err error
	if row.RollbackLog, err = withWritesStopped(row.RollbackLog, "earlier"); err != nil {
		t.Fatal(err)
	}
	if err := o.instances.Update(row); err != nil {
		t.Fatal(err)
	}
}

// The lease can drop while a restore waits, and another copy of the platform puts the project back in service:
// the restore must then close nothing, copy nothing and leave the project as that copy left it.
func TestARestoreThatLosesItsLeaseWhileItWaitsClosesNothing(t *testing.T) {
	for _, copies := range []int64{1, 3} {
		for _, stopped := range []bool{false, true} {
			for _, lostAt := range []int{1, 5} {
				t.Run(fmt.Sprintf("copies %d/stopped before %v/lost at wait %d", copies, stopped, lostAt), func(t *testing.T) {
					requireNothingClosedAfterTheLoss(t, copies, stopped, lostAt, (*realWorld).otherCopy)
				})
			}
		}
	}
}

// The same where the lease drops and nobody comes until later: the next pass returns the project.
func TestARestoreWhoseLeaseDropsUnnoticedWhileItWaitsIsReturnedByTheNextPass(t *testing.T) {
	for _, stopped := range []bool{false, true} {
		t.Run(fmt.Sprintf("stopped before %v", stopped), func(t *testing.T) {
			requireNothingClosedAfterTheLoss(t, 3, stopped, 1, func(w *realWorld, _ openedLab) { w.loseLease() })
		})
	}
}

func requireNothingClosedAfterTheLoss(t *testing.T, copies int64, stopped bool, lostAt int, lose func(*realWorld, openedLab)) {
	t.Helper()
	o, w, s := newServerWorld(t, copies)
	if stopped {
		stoppedByAnEarlierRestore(t, o, w)
	} else if err := w.StopWrites(context.Background(), nil); err != nil {
		t.Fatal(err)
	}
	w.lab.mock.CRDs[sourceClusterKey] = k8s.WithWritesReopening(w.lab.mock.CRDs[sourceClusterKey], newStopRun())
	waits := 0
	o.restorer.after = func(d time.Duration) <-chan time.Time {
		waits++
		ageOpening(t, w, d)
		if waits == lostAt {
			lose(w, o)
		}
		return immediately(d)
	}
	want := RestoreNotStarted
	if stopped {
		want = stoppedNotStarted
	}
	err := w.run(o)
	var said *InPlaceRestoreError
	if !errors.As(err, &said) || said.Public != want || !errors.Is(err, errRunLost) {
		t.Fatalf("answer %v", err)
	}
	if copied := restoreSteps(o.inPlaceWorld, "safety-backup"); copied != 0 || w.removals() != 0 {
		t.Fatalf("copied %d times, removed %d", copied, w.removals())
	}
	s2 := o.recovery()
	s2.SetRestoreWriteResumer(w.ResumeWrites)
	s2.RecoverInterruptedInPlaceRestores(context.Background())
	row := stopRowOf(t, o.inPlaceWorld)
	if row.Status != string(domain.StatusActive) || !s.open || writesStoppedOn(row) {
		t.Fatalf("row %s/%s %q, open %v", row.Status, row.CurrentStep, row.FailureReason, s.open)
	}
}
