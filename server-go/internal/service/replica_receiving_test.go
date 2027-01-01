package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
)

// dataUntil is when the source made the last change the cut-off replica of these tests holds.
var dataUntil = time.Date(2027, 1, 2, 14, 5, 0, 0, time.UTC)

// receivingLab is a source with one replica whose databases answer what the test says.
type receivingLab struct {
	*promotable
	alerts  *AlertingService
	monitor *ReplicaReceivingMonitor
	mails   *changeRecorder
	now     time.Time
	// receiver, held and source are the answers to the three questions; an error is a database that cannot be asked.
	receiver, held, source string
	receiverErr, sourceErr error
	sourceAsked, asked     int
	mu                     sync.Mutex
}

type changeRecorder struct{ raised, resolved []domain.Alert }

func (r *changeRecorder) Notify(_ context.Context, change AlertChange) {
	if change.Raised != nil {
		r.raised = append(r.raised, *change.Raised)
	}
	if change.Resolved != nil {
		r.resolved = append(r.resolved, *change.Resolved)
	}
}

func newReceivingLab(t *testing.T) *receivingLab {
	t.Helper()
	lab := &receivingLab{promotable: newPromotable(t), alerts: NewAlertingService(t.TempDir()), mails: &changeRecorder{},
		now: time.Date(2027, 1, 2, 15, 0, 0, 0, time.UTC), held: "0/3026AE0|1798898700"}
	name := lab.promotable.source.Infra.PostgresCluster()
	lab.kube.CRDs[lab.promotable.source.Namespace+"/"+name] = &unstructured.Unstructured{Object: map[string]any{
		"metadata": map[string]any{"name": name}, "status": map[string]any{"currentPrimary": name + "-1"}}}
	lab.svc.k8sClient = labClient{MockClient: lab.kube, lab: lab}
	lab.monitor = NewReplicaReceivingMonitor(lab.svc, lab.alerts, func() time.Time { return lab.now })
	lab.monitor.SetNotifier(lab.mails)
	lab.streams()
	return lab
}

// labClient answers the questions itself: the shared mock adds a line of its own to an answer about the WAL position.
type labClient struct {
	*k8s.MockClient
	lab *receivingLab
}

func (c labClient) ExecInPod(_ context.Context, _, _, _ string, cmd []string) (string, error) {
	return c.lab.answer(cmd)
}

func (l *receivingLab) answer(cmd []string) (string, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.asked++
	statement := cmd[len(cmd)-1]
	switch {
	case strings.Contains(statement, "pg_stat_wal_receiver"):
		return l.receiver, l.receiverErr
	case strings.Contains(statement, "pg_ls_waldir"):
		l.sourceAsked++
		if !strings.Contains(statement, "0/3026AE0") {
			return "", errors.New("the source was not asked for the replica's position")
		}
		return l.source, l.sourceErr
	case strings.Contains(statement, "pg_last_wal_replay_lsn"):
		return l.held, nil
	}
	return "", errors.New("unexpected " + statement)
}

func (l *receivingLab) streams() { l.receiver, l.sourceErr = "0|12|streaming", nil }
func (l *receivingLab) cutOff()  { l.receiver, l.source = "", "285054664|t" }
func (l *receivingLab) lost()    { l.receiver, l.source = "", "637376200|f" }

// minutes runs one pass a minute, as the metrics loop does.
func (l *receivingLab) minutes(n int) {
	for range n {
		l.monitor.Sample(context.Background())
		l.now = l.now.Add(time.Minute)
	}
}

func (l *receivingLab) setStatus(t *testing.T, projectID string, status domain.ProvisioningStage) {
	t.Helper()
	inst, err := l.svc.store.FindByProjectID(projectID)
	if err != nil || inst == nil {
		t.Fatalf("find %s: %v", projectID, err)
	}
	inst.Status = string(status)
	if err := l.svc.store.Update(inst); err != nil {
		t.Fatal(err)
	}
}

func (l *receivingLab) wantMails(t *testing.T, raised, resolved int) {
	t.Helper()
	if len(l.mails.raised) != raised || len(l.mails.resolved) != resolved {
		t.Fatalf("staff were told %d opened and %d closed, want %d and %d: %+v", len(l.mails.raised), len(l.mails.resolved), raised, resolved, l.mails.raised)
	}
}

func TestReplicaLag_SaysWhatACutOffReplicaLacksAndSinceWhen(t *testing.T) {
	refused := errors.New("exec refused")
	cases := map[string]struct {
		set   func(*receivingLab)
		state domain.ReplicaState
		bytes *int64
		until *time.Time
	}{
		"receiving":                        {(*receivingLab).streams, domain.ReplicaReceiving, ptr[int64](0), nil},
		"cut off":                          {(*receivingLab).cutOff, domain.ReplicaNotReceiving, ptr[int64](285054664), &dataUntil},
		"too far behind":                   {(*receivingLab).lost, domain.ReplicaLost, ptr[int64](637376200), &dataUntil},
		"cut off and nothing is missing":   {func(l *receivingLab) { l.receiver, l.source = "", "0|f" }, domain.ReplicaNotReceiving, ptr[int64](0), &dataUntil},
		"the source cannot be asked":       {func(l *receivingLab) { l.receiver, l.sourceErr = "", refused }, domain.ReplicaUnknown, nil, &dataUntil},
		"the source answers nonsense":      {func(l *receivingLab) { l.receiver, l.source = "", "much" }, domain.ReplicaUnknown, nil, &dataUntil},
		"the replica names no last change": {func(l *receivingLab) { l.cutOff(); l.held = "0/3026AE0|" }, domain.ReplicaNotReceiving, ptr[int64](285054664), nil},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			lab := newReceivingLab(t)
			c.set(lab)
			lag, err := lab.svc.ReplicaLag(context.Background(), lab.replica)
			if err != nil {
				t.Fatal(err)
			}
			if lag.State != c.state || !reflect.DeepEqual(lag.Bytes, c.bytes) || lag.Streaming != (c.state == domain.ReplicaReceiving) {
				t.Errorf("lag %s, want %s and %v bytes", asJSON(t, lag), c.state, c.bytes)
			}
			if (lag.DataUntil == nil) != (c.until == nil) || (c.until != nil && !lag.DataUntil.Equal(*c.until)) {
				t.Errorf("data until %v, want %v", lag.DataUntil, c.until)
			}
		})
	}
}

func TestReplicaLag_AStoppedSourceIsNamedAndNotAsked(t *testing.T) {
	lab := newReceivingLab(t)
	lab.cutOff()
	lab.setStatus(t, replicaSrcID, domain.StatusPaused)
	lag, err := lab.svc.ReplicaLag(context.Background(), lab.replica)
	if err != nil || lag.State != domain.ReplicaSourceStopped || lab.sourceAsked != 0 {
		t.Fatalf("lag %+v, %v, the source asked %d times", lag, err, lab.sourceAsked)
	}
}

// A position goes into a statement on the source: only a position may.
func TestReplicaLag_OnlyAPositionIsTakenToTheSource(t *testing.T) {
	lab := newReceivingLab(t)
	lab.cutOff()
	lab.held = "0/1'; DROP TABLE t; --|1798898700"
	if lag, err := lab.svc.ReplicaLag(context.Background(), lab.replica); err == nil || lab.sourceAsked != 0 {
		t.Fatalf("lag %+v, %v, the source asked %d times", lag, err, lab.sourceAsked)
	}
}

// "Lost" tells a customer to delete a replica: only the source's own plain answer that the file is gone says it.
func TestReplicaLag_LostIsSaidOnlyOnThePlainAnswerOfTheSource(t *testing.T) {
	odd := map[string]string{
		"nothing": "", "words": "much", "one field": "637376200", "no number": "|f", "no yes or no": "637376200|", "another word": "637376200|false?",
		"three fields": "637376200|f|f", "two rows": "637376200|f\n1|t", "a replica ahead of its source": "-5|f", "an error text": "ERROR: f",
	}
	for name, answer := range odd {
		lab := newReceivingLab(t)
		lab.receiver, lab.source = "", answer
		wantUnknown(t, lab, name)
	}
	for name, failure := range map[string]error{"a refusal": errors.New("exec refused"), "a timeout": context.DeadlineExceeded} {
		lab := newReceivingLab(t)
		lab.lost()
		lab.sourceErr = failure
		wantUnknown(t, lab, name)
	}
}

func wantUnknown(t *testing.T, lab *receivingLab, name string) {
	t.Helper()
	lag, err := lab.svc.ReplicaLag(context.Background(), lab.replica)
	if err != nil || lag.State != domain.ReplicaUnknown || lag.Streaming || lag.Bytes != nil {
		t.Errorf("%s: lag %s, %v, want unknown", name, asJSON(t, lag), err)
		return
	}
	if lab.sourceAsked != 1 {
		t.Errorf("%s: the source was asked %d times, want once: an answer never given proves nothing", name, lab.sourceAsked)
	}
	lab.minutes(30)
	for _, mail := range lab.mails.raised {
		if strings.Contains(mail.Message, "deleted and made again") {
			t.Errorf("%s tells staff to delete the replica: %s", name, mail.Message)
		}
	}
}

func asJSON(t *testing.T, value any) string {
	t.Helper()
	body, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return string(body)
}

// What was not measured is left out of the answer; a Studio that knows only the old fields keeps working with it.
func TestReplicaLag_TheAnswerNamesNoBytesItDoesNotKnow(t *testing.T) {
	cases := map[string]struct {
		set  func(*receivingLab)
		want string
	}{
		"receiving, letter by letter": {(*receivingLab).streams, `{"streaming":true,"bytes":0,"seconds":0,"state":"receiving"}`},
		"cut off":                     {(*receivingLab).cutOff, `{"streaming":false,"bytes":285054664,"state":"not_receiving","dataUntil":"2027-01-02T14:05:00Z"}`},
		"lost":                        {(*receivingLab).lost, `{"streaming":false,"bytes":637376200,"state":"lost","dataUntil":"2027-01-02T14:05:00Z"}`},
		"the source gives no answer":  {func(l *receivingLab) { l.cutOff(); l.sourceErr = errors.New("refused") }, `{"streaming":false,"state":"unknown","dataUntil":"2027-01-02T14:05:00Z"}`},
	}
	for name, c := range cases {
		lab := newReceivingLab(t)
		c.set(lab)
		lag, err := lab.svc.ReplicaLag(context.Background(), lab.replica)
		if err != nil {
			t.Fatal(err)
		}
		if got := asJSON(t, lag); got != c.want {
			t.Errorf("%s is answered as %s, want %s", name, got, c.want)
		}
	}
}

// A replica that was just started replays its own files first: it has no received position, and its source, which
// dropped those changes long ago, must not be asked about it.
func TestReplicaLag_AReplicaStillReadingItsOwnFilesIsNotLost(t *testing.T) {
	lab := newReceivingLab(t)
	lab.lost()
	lab.held = "|1798898700"
	lag, err := lab.svc.ReplicaLag(context.Background(), lab.replica)
	if err != nil || lag.State != domain.ReplicaUnknown || lab.sourceAsked != 0 {
		t.Fatalf("lag %s, %v, the source asked %d times; want unknown and no question", asJSON(t, lag), err, lab.sourceAsked)
	}
	lab.minutes(1)
	lab.wantMails(t, 0, 0)
}

func TestReplicaLag_AReceivingReplicaCostsOneQuestion(t *testing.T) {
	lab := newReceivingLab(t)
	before := lab.asked
	if _, err := lab.svc.ReplicaLag(context.Background(), lab.replica); err != nil {
		t.Fatal(err)
	}
	if asked := lab.asked - before; asked != 1 {
		t.Errorf("a receiving replica was asked %d questions, want 1", asked)
	}
	lab.cutOff()
	before = lab.asked
	if _, err := lab.svc.ReplicaLag(context.Background(), lab.replica); err != nil {
		t.Fatal(err)
	}
	if asked := lab.asked - before; asked != 3 {
		t.Errorf("a cut-off replica was asked %d questions, want 3", asked)
	}
}

// slowExec answers each question after a while, or when the caller's time is over.
type slowExec struct {
	k8s.KubeClient
	takes time.Duration
}

func (c slowExec) ExecInPod(ctx context.Context, namespace, pod, container string, cmd []string) (string, error) {
	select {
	case <-time.After(c.takes):
		return c.KubeClient.ExecInPod(ctx, namespace, pod, container, cmd)
	case <-ctx.Done():
		return "", ctx.Err()
	}
}

func TestReplicaLag_AllItsQuestionsShareOneLimit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		lab := newReceivingLab(t)
		lab.lost()
		lab.svc.k8sClient = slowExec{KubeClient: lab.svc.k8sClient, takes: 2 * time.Second}
		began := time.Now()
		lag, err := lab.svc.ReplicaLag(context.Background(), lab.replica)
		if took := time.Since(began); took > 5*time.Second {
			t.Errorf("the questions took %s together, want at most 5s", took)
		}
		if err != nil || lag.State != domain.ReplicaUnknown {
			t.Errorf("lag %+v, %v, want unknown: the source had no time to answer", lag, err)
		}
	})
}

// One limit holds for all replicas together, and one that ignores it is not waited for.
func TestReplicaReceiving_AllReplicasShareOneLimit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		lab := newReceivingLab(t)
		for n := range 200 {
			more := lab.replica.Clone()
			more.ProjectID = fmt.Sprintf("proj-hang%04d", n)
			if err := lab.svc.store.Create(more); err != nil {
				t.Fatal(err)
			}
		}
		release := make(chan struct{})
		defer close(release)
		lab.monitor.lagOf = func(context.Context, *domain.DatabaseInstance) (*domain.ReplicaLag, error) {
			<-release
			return nil, errors.New("released")
		}
		for range 3 {
			began := time.Now()
			lab.monitor.Sample(context.Background())
			if took := time.Since(began); took == 0 || took > replicaPassLimit {
				t.Fatalf("a pass over hanging replicas took %s, want it to end at the limit %s", took, replicaPassLimit)
			}
		}
		lab.wantMails(t, 0, 0)
	})
}

// EXC-1604: the loop that feeds the bill and the charts never waits for the replica check.
func TestMetricsLoop_AHangingOrBrokenReplicaCheckDelaysNoSample(t *testing.T) {
	t.Run("hangs", func(t *testing.T) { synctest.Test(t, func(t *testing.T) { runBesideStuckCheck(t, true, 1) }) })
	t.Run("panics", func(t *testing.T) { synctest.Test(t, func(t *testing.T) { runBesideStuckCheck(t, false, 3) }) })
}

// runBesideStuckCheck lets the loop run three minutes beside a check that hangs or panics, and counts its samples.
func runBesideStuckCheck(t *testing.T, hangs bool, wantBegun int) {
	t.Helper()
	metrics, history, _, _, _ := samplerFixture(t)
	check := &stuckCheck{release: make(chan struct{}), hangs: hangs, sampled: history.count}
	metrics.SetReplicaCheck(check)
	stop := metrics.StartSampler(t.Context(), alwaysLeading{}, time.Minute)
	for minute := 1; minute <= 3; minute++ {
		time.Sleep(time.Minute)
		synctest.Wait()
		if got := history.count(); got != 2*minute {
			t.Errorf("after minute %d there are %d samples, want %d", minute, got, 2*minute)
		}
	}
	stop()
	close(check.release)
	synctest.Wait()
	if check.begun != wantBegun {
		t.Errorf("the check began %d times, want %d: never two at once, and again after a panic", check.begun, wantBegun)
	}
	if check.early {
		t.Error("the check began before the samples of its minute were written")
	}
}

type alwaysLeading struct{}

func (alwaysLeading) IsLeader(context.Context) (bool, error) { return true, nil }

type stuckCheck struct {
	release chan struct{}
	hangs   bool
	begun   int
	early   bool
	sampled func() int
}

func (c *stuckCheck) Sample(context.Context) {
	c.begun++
	c.early = c.early || c.sampled() < 2*c.begun
	if !c.hangs {
		panic("the replica check broke")
	}
	<-c.release
}

func (f *fakeMetricsHistory) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.rows)
}

func TestReplicaReceiving_ACutOffReplicaRaisesOneAlarmAndClosesIt(t *testing.T) {
	lab := newReceivingLab(t)
	lab.cutOff()
	lab.minutes(10)
	lab.wantMails(t, 0, 0)
	lab.minutes(30)
	lab.wantMails(t, 1, 0)
	message := lab.mails.raised[0].Message
	for _, part := range []string{lab.replica.ProjectID, replicaSrcID, "2027-01-02 14:05 UTC"} {
		if !strings.Contains(message, part) {
			t.Errorf("the alarm does not say %q: %s", part, message)
		}
	}
	if lab.mails.raised[0].ProjectID != "" {
		t.Error("the alarm is the customer's, not the staff's")
	}
	lab.lost()
	lab.minutes(5)
	lab.wantMails(t, 1, 0)
	lab.streams()
	lab.minutes(2)
	lab.wantMails(t, 1, 1)
}

func TestReplicaReceiving_ALostReplicaRaisesAtOnceAndSaysItMustBeMadeAgain(t *testing.T) {
	lab := newReceivingLab(t)
	lab.lost()
	lab.minutes(1)
	lab.wantMails(t, 1, 0)
	message := lab.mails.raised[0].Message
	if !strings.Contains(message, "made again") || strings.Contains(message, "minutes") {
		t.Errorf("the alarm does not say what to do, or names a time nobody measured: %s", message)
	}
}

func TestReplicaReceiving_AShortBreakRaisesNothingAndTheClockStartsAgain(t *testing.T) {
	lab := newReceivingLab(t)
	for range 3 {
		lab.cutOff()
		lab.minutes(8)
		lab.streams()
		lab.minutes(2)
	}
	lab.wantMails(t, 0, 0)
}

func TestReplicaReceiving_ASourceOfflineOnPurposeRaisesNothingAndClosesTheAlarm(t *testing.T) {
	lab := newReceivingLab(t)
	lab.setStatus(t, replicaSrcID, domain.StatusPaused)
	lab.cutOff()
	lab.minutes(60)
	lab.wantMails(t, 0, 0)

	lab.setStatus(t, replicaSrcID, domain.StatusActive)
	lab.minutes(12)
	lab.wantMails(t, 1, 0)
	lab.setStatus(t, replicaSrcID, domain.StatusPaused)
	lab.minutes(1)
	lab.wantMails(t, 1, 1)
}

// A replica that cannot be asked opens no alarm and closes none. One that says itself that it receives nothing counts,
// whatever its source says.
func TestReplicaReceiving_WhatCannotBeAskedNeitherOpensNorCloses(t *testing.T) {
	refused := errors.New("exec refused")
	t.Run("the replica", func(t *testing.T) {
		lab := newReceivingLab(t)
		lab.receiverErr = refused
		lab.minutes(60)
		lab.wantMails(t, 0, 0)
		lab.receiverErr = nil
		lab.cutOff()
		lab.minutes(12)
		lab.wantMails(t, 1, 0)
		lab.receiverErr = refused
		lab.minutes(60)
		lab.wantMails(t, 1, 0)
	})
	t.Run("the source", func(t *testing.T) {
		lab := newReceivingLab(t)
		lab.cutOff()
		lab.sourceErr = refused
		lab.minutes(10)
		lab.wantMails(t, 0, 0)
		lab.minutes(60)
		lab.wantMails(t, 1, 0)
		if message := lab.mails.raised[0].Message; !strings.Contains(message, "what is missing is not known: its source could not be asked") {
			t.Errorf("the alarm claims more than is known: %s", message)
		}
	})
}

// A server that saw one bad look, lost the lead and leads again hours later does not count the hours between.
func TestReplicaReceiving_AnOldClockIsForgotten(t *testing.T) {
	lab := newReceivingLab(t)
	lab.cutOff()
	lab.minutes(1)
	lab.now = lab.now.Add(3 * time.Hour)
	lab.minutes(5)
	lab.wantMails(t, 0, 0)
	lab.minutes(7)
	lab.wantMails(t, 1, 0)
}

func TestReplicaReceiving_OnlyARunningReplicaIsJudged(t *testing.T) {
	for name, status := range map[string]domain.ProvisioningStage{
		"being built": domain.StatusProvisioning, "failed": domain.StageFailed, "paused": domain.StatusPaused,
	} {
		t.Run(name, func(t *testing.T) {
			lab := newReceivingLab(t)
			lab.lost()
			lab.setStatus(t, lab.replica.ProjectID, status)
			lab.minutes(30)
			lab.wantMails(t, 0, 0)
		})
	}
}

// A lost replica connects for an instant at every try, so one look that finds it receiving ends nothing.
func TestReplicaReceiving_OneGoodLookDoesNotCloseTheAlarm(t *testing.T) {
	lab := newReceivingLab(t)
	lab.lost()
	lab.minutes(1)
	for range 5 {
		lab.streams()
		lab.minutes(1)
		lab.lost()
		lab.minutes(1)
	}
	lab.wantMails(t, 1, 0)
}

func TestReplicaReceiving_AReplicaBeingPromotedIsNotJudged(t *testing.T) {
	lab := newReceivingLab(t)
	lab.lost()
	inst, err := lab.svc.store.FindByProjectID(lab.replica.ProjectID)
	if err != nil {
		t.Fatal(err)
	}
	inst.CurrentStage = domain.StagePromoting
	if err := lab.svc.store.Update(inst); err != nil {
		t.Fatal(err)
	}
	lab.minutes(30)
	lab.wantMails(t, 0, 0)
}

// The questions take seconds: what was deleted, paused or marked for promotion meanwhile is not told to staff.
func TestReplicaReceiving_ARowThatChangedDuringTheCheckIsNotJudged(t *testing.T) {
	changes := map[string]func(*receivingLab, *domain.DatabaseInstance) error{
		"deleted": func(l *receivingLab, row *domain.DatabaseInstance) error { return l.svc.store.Delete(row.ProjectID) },
		"paused": func(l *receivingLab, row *domain.DatabaseInstance) error {
			row.Status = string(domain.StatusPaused)
			return l.svc.store.Update(row)
		},
		"being promoted": func(l *receivingLab, row *domain.DatabaseInstance) error {
			row.CurrentStage = domain.StagePromoting
			return l.svc.store.Update(row)
		},
		"promoted": func(l *receivingLab, row *domain.DatabaseInstance) error {
			row.Kind, row.SourceProjectID = domain.KindPrimary, ""
			return l.svc.store.Update(row)
		},
	}
	for name, change := range changes {
		t.Run(name, func(t *testing.T) {
			lab := newReceivingLab(t)
			lab.lost()
			lab.monitor.lagOf = func(ctx context.Context, replica *domain.DatabaseInstance) (*domain.ReplicaLag, error) {
				lag, err := lab.svc.ReplicaLag(ctx, replica)
				return lag, errors.Join(err, change(lab, replica.Clone()))
			}
			lab.minutes(1)
			lab.wantMails(t, 0, 0)
		})
	}
}

func TestReplicaReceiving_ADeletedReplicaClosesItsAlarm(t *testing.T) {
	lab := newReceivingLab(t)
	lab.lost()
	lab.minutes(1)
	lab.wantMails(t, 1, 0)
	if err := lab.svc.store.Delete(lab.replica.ProjectID); err != nil {
		t.Fatal(err)
	}
	lab.minutes(1)
	lab.wantMails(t, 1, 1)
}

func TestReplicaReceiving_ARestartOfOursKeepsAnOpenAlarm(t *testing.T) {
	lab := newReceivingLab(t)
	lab.cutOff()
	lab.minutes(12)
	lab.monitor = NewReplicaReceivingMonitor(lab.svc, lab.alerts, func() time.Time { return lab.now })
	lab.monitor.SetNotifier(lab.mails)
	lab.minutes(30)
	lab.wantMails(t, 1, 0)
}
