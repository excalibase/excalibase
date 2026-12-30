package service

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// EXC-1378: a backup is read from a copy, where MySQL marks every event as a copy's, on or off. After a restore
// those events are named to the customer; the platform changes none of them.

const markedOff = "REPLICA_SIDE_DISABLED"

type fakeEvent struct {
	db, name, definer, status string
	runAt                     int64
}

// eventPods is one MySQL primary as far as its scheduled events go. It answers one question and refuses
// every other statement.
type eventPods struct {
	mu     sync.Mutex
	events []*fakeEvent
	// down fails every statement; cut answers without the last row.
	down, cut bool
	asked     int
	others    []string
	meanwhile func()
}

func (p *eventPods) StreamExecInPod(_ context.Context, _, _, _ string, cmd []string, stdin io.Reader, stdout io.Writer) error {
	if p.cut {
		_, err := io.Copy(io.Discard, stdin)
		return err
	}
	return answerWithEndRow(cmd, stdin, stdout, func(statements io.Reader, out io.Writer) error {
		content, err := io.ReadAll(statements)
		if err != nil {
			return err
		}
		return p.answer(string(content), out)
	})
}

func (p *eventPods) answer(statement string, out io.Writer) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.asked++
	if p.meanwhile != nil {
		p.meanwhile()
	}
	if p.down {
		return errors.New("command terminated with exit code 1")
	}
	if !strings.Contains(statement, "information_schema.EVENTS") || strings.Contains(statement, "ALTER ") {
		p.others = append(p.others, statement)
		return fmt.Errorf("unexpected statement %q", statement)
	}
	for _, e := range p.events {
		if e.status == markedOff {
			fmt.Fprintf(out, "%s\t%s\t%s\t%d\n", hexed(e.db), hexed(e.name), hexed(e.definer), e.runAt)
		}
	}
	return nil
}

func hexed(s string) string { return strings.ToUpper(hex.EncodeToString([]byte(s))) }

func offEvents(names ...string) *eventPods {
	pods := &eventPods{}
	for _, name := range names {
		db, event, _ := strings.Cut(name, ".")
		pods.events = append(pods.events, &fakeEvent{db: db, name: event, definer: "admin@%", status: markedOff})
	}
	return pods
}

type eventLab struct {
	*mysqlAdapterLab
}

func newEventLab(t *testing.T) *eventLab {
	t.Helper()
	lab := &eventLab{mysqlAdapterLab: newMySQLAdapterLab(t, sourceKeys()...)}
	lab.liveSourceCluster(t)
	lab.adapter.instances = emptyInstanceStore(t)
	lab.adapter.SetOperationClaimer(NewInProcessOperationClaimer())
	if err := lab.adapter.instances.Create(lab.source); err != nil {
		t.Fatal(err)
	}
	return lab
}

func (lab *eventLab) cluster() *unstructured.Unstructured { return lab.mock.CRDs[sourceClusterKey] }

// restored rebuilds the database by a restore, loaded and open, with pods as its primary.
func (lab *eventLab) restored(t *testing.T, pods PodStreamer) {
	t.Helper()
	restored, err := k8s.WithMySQLRestore(lab.cluster(), k8s.MySQLRestoreSource{Namespace: mysqlSourceNS, ProjectID: mysqlSourceProject,
		Point: at(6, 0), CredentialsSecret: "creds"}, k8s.MySQLBackupOpts{Disk: "5Gi", Plan: config.TierConfig{CPU: "0.5", Memory: "1Gi"},
		Store: k8s.MySQLBackupStore{Bucket: "backups", Endpoint: testR2Endpoint}})
	if err != nil {
		t.Fatal(err)
	}
	set(t, restored, "2026-12-29T06:10:00Z", "status", "restoredTime")
	if err := unstructured.SetNestedField(restored.Object, int64(0), "status", "currentPrimaryIndex"); err != nil {
		t.Fatal(err)
	}
	lab.mock.CRDs[sourceClusterKey] = restored
	lab.adapter.SetPodStreamer(pods)
}

func set(t *testing.T, cluster *unstructured.Unstructured, value string, path ...string) {
	t.Helper()
	if err := unstructured.SetNestedField(cluster.Object, value, path...); err != nil {
		t.Fatal(err)
	}
}

func (lab *eventLab) row(t *testing.T) *domain.DatabaseInstance {
	t.Helper()
	row, err := lab.adapter.instances.FindByProjectID(lab.source.ProjectID)
	if err != nil {
		t.Fatal(err)
	}
	return row
}

func (lab *eventLab) look(t *testing.T) {
	t.Helper()
	if err := lab.adapter.lookAtRestoredEvents(context.Background(), lab.row(t)); err != nil {
		t.Fatalf("lookAtRestoredEvents: %v", err)
	}
}

func (lab *eventLab) lookFails(t *testing.T) {
	t.Helper()
	if err := lab.adapter.lookAtRestoredEvents(context.Background(), lab.row(t)); err == nil {
		t.Fatal("the look was called done")
	}
}

func (lab *eventLab) named(t *testing.T) []string {
	t.Helper()
	var names []string
	for _, event := range EventsToCheck(lab.row(t).RollbackLog, at(12, 0)) {
		names = append(names, event.Name)
	}
	return names
}

func (lab *eventLab) requireNamed(t *testing.T, want ...string) {
	t.Helper()
	if got := lab.named(t); !slices.Equal(got, want) {
		t.Errorf("events named %q, want %q", got, want)
	}
}

func (lab *eventLab) marked() bool { return k8s.EventsPending(lab.cluster()) }

func TestARestoreNamesTheEventsLeftOffAndSwitchesNothingOn(t *testing.T) {
	lab := newEventLab(t)
	pods := offEvents("app.nightly", "shop.old")
	pods.events = append(pods.events, &fakeEvent{db: "app", name: "kept_off", definer: "admin@%", status: "DISABLED"})
	lab.restored(t, pods)
	lab.look(t)

	lab.requireNamed(t, "app.nightly", "shop.old")
	want := domain.EventToCheck{Name: "app.nightly", Definer: "admin@%",
		SwitchOn: "ALTER DEFINER=`admin`@`%` EVENT `app`.`nightly` ENABLE;"}
	if got := EventsToCheck(lab.row(t).RollbackLog, at(12, 0)); len(got) == 0 || got[0] != want {
		t.Errorf("named %+v, want %+v first", got, want)
	}
	if len(pods.others) != 0 || lab.marked() {
		t.Errorf("statements %q, still marked %v", pods.others, lab.marked())
	}
}

func TestTheNoticeGoesAwayAsTheEventsAreSwitchedOnOffOrDropped(t *testing.T) {
	lab := newEventLab(t)
	pods := offEvents("app.one", "app.two", "app.three")
	lab.restored(t, pods)
	lab.look(t)

	pods.events[0].status = "ENABLED"
	lab.look(t)
	lab.requireNamed(t, "app.two", "app.three")
	pods.events[1].status = "DISABLED"
	pods.events = pods.events[:2]
	lab.look(t)
	lab.requireNamed(t)
	if log := lab.row(t).RollbackLog; log != "" {
		t.Errorf("left with the project: %q", log)
	}
	asked := pods.asked
	lab.look(t)
	if pods.asked != asked {
		t.Error("a database with nothing to name is still asked")
	}
}

// After a switch of the primary MySQL marks events the restore did not leave off.
func TestAnEventMarkedOnlyAfterTheFirstLookIsNotAdded(t *testing.T) {
	lab := newEventLab(t)
	pods := offEvents("app.one")
	lab.restored(t, pods)
	lab.look(t)
	pods.events = append(pods.events, &fakeEvent{db: "app", name: "later", definer: "admin@%", status: markedOff})
	lab.look(t)
	lab.requireNamed(t, "app.one")
}

func TestADatabaseThatWasNeverRestoredIsNotAsked(t *testing.T) {
	lab := newEventLab(t)
	pods := offEvents("app.one")
	lab.adapter.SetPodStreamer(pods)
	lab.look(t)
	lab.requireNamed(t)
	if pods.asked != 0 {
		t.Errorf("asked %d times", pods.asked)
	}
}

func TestADatabaseStillLoadingShutOrNotOpenIsLookedAtLater(t *testing.T) {
	for name, block := range map[string]func(*testing.T, *eventLab){
		"loading": func(_ *testing.T, lab *eventLab) {
			unstructured.RemoveNestedField(lab.cluster().Object, "status", "restoredTime")
		},
		"shut": func(_ *testing.T, lab *eventLab) {
			lab.mock.CRDs[sourceClusterKey] = k8s.WithRestoreShut(lab.cluster())
		},
		"restoring": func(t *testing.T, lab *eventLab) {
			row := lab.row(t)
			row.Status = string(domain.StatusRestoring)
			if err := lab.adapter.instances.Update(row); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			lab := newEventLab(t)
			pods := offEvents("app.one")
			lab.restored(t, pods)
			block(t, lab)
			lab.look(t)
			lab.requireNamed(t)
			if pods.asked != 0 || !lab.marked() {
				t.Errorf("asked %d times, still marked %v", pods.asked, lab.marked())
			}
		})
	}
}

func TestADatabaseThatCannotBeReadIsNeverNoEvents(t *testing.T) {
	for name, broken := range map[string]func(*eventLab, *eventPods){
		"refused":    func(_ *eventLab, pods *eventPods) { pods.down = true },
		"cut answer": func(_ *eventLab, pods *eventPods) { pods.cut = true },
		"no primary": func(lab *eventLab, _ *eventPods) {
			unstructured.RemoveNestedField(lab.cluster().Object, "status", "currentPrimaryIndex")
		},
		"not wired": func(lab *eventLab, _ *eventPods) { lab.adapter.SetPodStreamer(nil) },
	} {
		t.Run(name, func(t *testing.T) {
			lab := newEventLab(t)
			pods := offEvents("app.one")
			lab.restored(t, pods)
			lab.look(t)
			lab.restored(t, pods)
			broken(lab, pods)
			lab.lookFails(t)
			lab.requireNamed(t, "app.one")
			if !lab.marked() {
				t.Error("the mark is gone")
			}
		})
	}
}

func TestAClusterOrProjectRowThatCannotBeReadChangesNothing(t *testing.T) {
	for name, broken := range map[string]func(*eventLab){
		"no cluster":     func(lab *eventLab) { delete(lab.mock.CRDs, sourceClusterKey) },
		"no project row": func(lab *eventLab) { lab.adapter.instances = emptyInstanceStore(t) },
		"no store":       func(lab *eventLab) { lab.adapter.instances = nil },
	} {
		t.Run(name, func(t *testing.T) {
			lab := newEventLab(t)
			lab.restored(t, offEvents("app.one"))
			row, cluster := lab.row(t), lab.cluster()
			broken(lab)
			if err := lab.adapter.lookAtRestoredEvents(context.Background(), row); err == nil {
				t.Fatal("the look was called done")
			}
			if !k8s.EventsPending(cluster) {
				t.Error("the mark is gone")
			}
		})
	}
}

// hungPods never answers; it keeps how long it was given.
type hungPods struct{ given time.Duration }

func (p *hungPods) StreamExecInPod(ctx context.Context, _, _, _ string, _ []string, _ io.Reader, _ io.Writer) error {
	if deadline, bounded := ctx.Deadline(); bounded {
		p.given = time.Until(deadline)
	}
	<-ctx.Done()
	return ctx.Err()
}

func TestAPrimaryThatHangsIsGivenALimit(t *testing.T) {
	lab := newEventLab(t)
	hung := &hungPods{}
	lab.restored(t, hung)
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if err := lab.adapter.lookAtRestoredEvents(ctx, lab.row(t)); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("lookAtRestoredEvents: %v", err)
	}
	long, stop := context.WithTimeout(context.Background(), time.Hour)
	stop()
	_ = lab.adapter.lookAtRestoredEvents(long, lab.row(t))
	if hung.given <= 0 || hung.given > mysqlEventsLimit {
		t.Errorf("the primary was given %s", hung.given)
	}
}

func TestAListThatCannotBeStoredKeepsTheMark(t *testing.T) {
	lab := newEventLab(t)
	lab.restored(t, offEvents("app.one"))
	store := lab.adapter.instances
	lab.adapter.instances = &refusingLog{InstanceStore: store}
	lab.lookFails(t)
	if !lab.marked() {
		t.Fatal("the mark is gone and nothing is named")
	}
	lab.adapter.instances = store
	lab.look(t)
	lab.requireNamed(t, "app.one")
}

// A restore that begins while the database is read owns the record from then on: it writes what it read before.
func TestARestoreThatBeginsDuringTheLookIsNotWrittenOver(t *testing.T) {
	lab := newEventLab(t)
	pods := offEvents("app.one")
	lab.restored(t, pods)
	pods.meanwhile = func() {
		row := lab.row(t)
		row.Status = string(domain.StatusRestoring)
		if err := lab.adapter.instances.Update(row); err != nil {
			t.Error(err)
		}
	}
	lab.lookFails(t)
	lab.requireNamed(t)
	if !lab.marked() {
		t.Error("the mark is gone and nothing is named")
	}
}

// A platform that stops after storing the list and before the mark is removed looks again.
func TestAPlatformThatDiesAfterStoringLooksAgain(t *testing.T) {
	lab := newEventLab(t)
	lab.restored(t, offEvents("app.one"))
	lab.adapter.kube = &clusterWritesFail{KubeClient: lab.mock}
	lab.lookFails(t)
	lab.requireNamed(t, "app.one")
	lab.adapter.kube = lab.mock
	lab.look(t)
	lab.requireNamed(t, "app.one")
	if lab.marked() {
		t.Error("still marked")
	}
}

type clusterWritesFail struct{ k8s.KubeClient }

func (clusterWritesFail) UpdateCRD(context.Context, schema.GroupVersionResource, string, *unstructured.Unstructured) error {
	return errors.New("the API server is away")
}

func TestASecondAndThirdRestoreReplaceTheList(t *testing.T) {
	lab := newEventLab(t)
	lab.restored(t, offEvents("app.first"))
	lab.look(t)
	lab.restored(t, offEvents("app.second"))
	lab.look(t)
	lab.requireNamed(t, "app.second")
	// The third leaves none off, as with one copy: the older list goes.
	lab.restored(t, offEvents())
	lab.look(t)
	lab.requireNamed(t)
	if lab.marked() {
		t.Error("still marked")
	}
}

// The cluster a second restore built while the first was looked at keeps its own mark.
func TestARestoreThatReplacesTheClusterDuringTheLookKeepsItsMark(t *testing.T) {
	lab := newEventLab(t)
	pods := offEvents("app.one")
	lab.restored(t, pods)
	lab.cluster().SetUID("first")
	pods.meanwhile = func() {
		second := lab.cluster().DeepCopy()
		second.SetUID("second")
		lab.mock.CRDs[sourceClusterKey] = second
	}
	lab.look(t)
	if !lab.marked() {
		t.Error("the second restore's mark is gone")
	}
}

func TestOddNamesAreQuotedAndAnEventWithoutADefinerHasNoStatement(t *testing.T) {
	lab := newEventLab(t)
	lab.restored(t, &eventPods{events: []*fakeEvent{
		{db: "a`b", name: "we ird\t`n;'ame\nü", definer: "o`w@ner@%", status: markedOff},
		{db: "app", name: "orphan", status: markedOff},
	}})
	lab.look(t)
	got := EventsToCheck(lab.row(t).RollbackLog, at(12, 0))
	if len(got) != 2 || got[0].SwitchOn != "ALTER DEFINER=`o``w@ner`@`%` EVENT `a``b`.`we ird\t``n;'ame\nü` ENABLE;" ||
		got[1].SwitchOn != "" {
		t.Errorf("named %+v", got)
	}
}

func TestAOneTimeEventWhoseTimeIsPastIsMarkedAsRunningAtOnce(t *testing.T) {
	lab := newEventLab(t)
	pods := offEvents("app.past", "app.ahead", "app.recurring")
	pods.events[0].runAt, pods.events[1].runAt = at(5, 0).Unix(), at(20, 0).Unix()
	lab.restored(t, pods)
	lab.look(t)
	atOnce := func(now time.Time) (got []bool) {
		for _, event := range EventsToCheck(lab.row(t).RollbackLog, now) {
			got = append(got, event.RunsAtOnce)
		}
		return got
	}
	if got := atOnce(at(12, 0)); !slices.Equal(got, []bool{true, false, false}) {
		t.Errorf("at noon %v", got)
	}
	// Its time passes while the notice stands.
	if got := atOnce(at(21, 0)); !slices.Equal(got, []bool{true, true, false}) {
		t.Errorf("in the evening %v", got)
	}
}

func TestEveryEventOfAVeryLongListIsNamed(t *testing.T) {
	lab := newEventLab(t)
	pods := &eventPods{}
	for n := range 2000 {
		pods.events = append(pods.events, &fakeEvent{db: "app", name: fmt.Sprintf("e%04d", n), definer: "admin@%", status: markedOff})
	}
	lab.restored(t, pods)
	lab.look(t)
	if got := lab.named(t); len(got) != 2000 || got[len(got)-1] != "app.e1999" {
		t.Errorf("%d named", len(got))
	}
}

func TestTheListLeavesOtherRecordsOfTheProject(t *testing.T) {
	lab := newEventLab(t)
	row := lab.row(t)
	var err error
	if row.RollbackLog, err = withSavedCopy("", "copy-1", "2026-12-29T05:00:00Z"); err != nil {
		t.Fatal(err)
	}
	if err := lab.adapter.instances.Update(row); err != nil {
		t.Fatal(err)
	}
	pods := offEvents("app.one")
	lab.restored(t, pods)
	lab.look(t)
	pods.events = nil
	lab.look(t)
	lab.requireNamed(t)
	if copies := SavedCopies(lab.row(t).RollbackLog); len(copies) != 1 {
		t.Errorf("saved copies %v", copies)
	}
}

func TestTwoLooksAtOnceNameTheSameEvents(t *testing.T) {
	lab := newEventLab(t)
	lab.restored(t, offEvents("app.one"))
	row := lab.row(t)
	var looks sync.WaitGroup
	for range 2 {
		looks.Add(1)
		go func() {
			defer looks.Done()
			// The look that loses the write of the cluster is done again.
			_ = lab.adapter.lookAtRestoredEvents(context.Background(), row)
		}()
	}
	looks.Wait()
	lab.look(t)
	lab.requireNamed(t, "app.one")
}

func TestTheSweepNamesTheEventsAfterARestore(t *testing.T) {
	lab := newEventLab(t)
	sweep := NewMySQLBinlogSweep(lab.adapter, lab.adapter.instances, NewLeadership(AlwaysLeader{}))
	lab.restored(t, offEvents("app.one"))
	sweep.care(context.Background(), lab.row(t))
	lab.requireNamed(t, "app.one")
}

type refusingLog struct{ storage.InstanceStore }

func (*refusingLog) RecordRollbackRetry(string, string, string, string) error {
	return errors.New("no space left")
}
