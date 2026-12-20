package service

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/excalibase/provisioning-poc/internal/storage"
)

// Bug 58: a password reset while a copy is not ready succeeds and says so; the
// old sessions on that copy end once it is ready, and only those opened before the reset.

const (
	lateReplica = rotProject + "-postgres-3"
	lateCutoff  = "2026-12-20T10:00:00.123456Z"
)

// pendingEnds is an in-memory storage.PendingSessionEndStore.
type pendingEnds struct {
	storage.InstanceStore
	mu   sync.Mutex
	rows map[string]storage.PendingSessionEnd
	fail error
}

func (p *pendingEnds) key(project, pod string) string { return project + "/" + pod }

func (p *pendingEnds) SavePendingSessionEnd(_ context.Context, row storage.PendingSessionEnd) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.fail != nil {
		return p.fail
	}
	if p.rows == nil {
		p.rows = map[string]storage.PendingSessionEnd{}
	}
	p.rows[p.key(row.ProjectID, row.Pod)] = storage.MergePendingSessionEnd(p.rows[p.key(row.ProjectID, row.Pod)], row)
	return nil
}

func (p *pendingEnds) PendingSessionEnds(_ context.Context, project string) ([]storage.PendingSessionEnd, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	var out []storage.PendingSessionEnd
	for _, row := range p.rows {
		if row.ProjectID == project {
			out = append(out, row)
		}
	}
	return out, nil
}

func (p *pendingEnds) ProjectsWithPendingSessionEnds(context.Context) ([]string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	seen := map[string]bool{}
	var out []string
	for _, row := range p.rows {
		if !seen[row.ProjectID] {
			seen[row.ProjectID] = true
			out = append(out, row.ProjectID)
		}
	}
	return out, nil
}

func (p *pendingEnds) ClearPendingSessionEnd(_ context.Context, project, pod string, resetAt time.Time) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if row, ok := p.rows[p.key(project, pod)]; ok && !row.ResetAt.After(resetAt) {
		delete(p.rows, p.key(project, pod))
	}
	return nil
}

// lateCopyHarness is a three-copy project whose third copy is not ready.
func lateCopyHarness(t *testing.T) (*rotationHarness, *pendingEnds) {
	t.Helper()
	h := newRotationHarness(t)
	h.clusterWithReplicas()
	h.readRoleOn()
	pending := &pendingEnds{InstanceStore: h.store}
	h.svc.store = pending
	h.setHealthy(rotPrimary, rotProject+"-postgres-2")
	h.kube.ExecAnswerInPod = func(pod string, _ []string) (string, error) {
		if pod == rotPrimary {
			return "2\n" + lateCutoff + "\n" + rotPrimaryLSN + "\n", nil
		}
		return "1\n", nil
	}
	return h, pending
}

func (h *rotationHarness) setHealthy(pods ...string) {
	cluster := h.kube.CRDs[rotNamespace+"/"+rotProject+postgresClusterSuffix]
	healthy := make([]any, len(pods))
	for i, pod := range pods {
		healthy[i] = pod
	}
	_ = unstructured.SetNestedField(cluster.Object, map[string]any{"healthy": healthy}, "status", "instancesStatus")
}

func (h *rotationHarness) setPrimary(pod string) {
	cluster := h.kube.CRDs[rotNamespace+"/"+rotProject+postgresClusterSuffix]
	_ = unstructured.SetNestedField(cluster.Object, pod, "status", "currentPrimary")
}

func (h *rotationHarness) removePod(pod string) {
	cluster := h.kube.CRDs[rotNamespace+"/"+rotProject+postgresClusterSuffix]
	_ = unstructured.SetNestedStringSlice(cluster.Object, []string{rotPrimary, rotProject + "-postgres-2"}, "status", "instanceNames")
}

func TestReset_ACopyThatIsNotReadySucceedsAndIsLeftForLater(t *testing.T) {
	h, pending := lateCopyHarness(t)

	answer, err := h.svc.RotateCredentials(context.Background(), rotProject)
	if err != nil {
		t.Fatalf("a copy that is not ready must not fail the reset: %v", err)
	}
	if answer.Password == "" {
		t.Fatal("the answer must carry the new password")
	}
	if answer.CopiesCatchingUp != 1 || answer.OldSessionsOpen {
		t.Fatalf("copiesCatchingUp=%d oldSessionsOpen=%v, want 1 and false", answer.CopiesCatchingUp, answer.OldSessionsOpen)
	}
	rows, _ := pending.PendingSessionEnds(context.Background(), rotProject)
	if len(rows) != 1 || rows[0].Pod != lateReplica || rows[0].Position != rotPrimaryLSN {
		t.Fatalf("pending = %+v, want the late copy at %s", rows, rotPrimaryLSN)
	}
	if got := rows[0].ResetAt.UTC().Format(time.RFC3339Nano); got != lateCutoff {
		t.Errorf("cutoff = %s, want the primary's clock %s", got, lateCutoff)
	}
	if len(rows[0].Roles) == 0 {
		t.Error("the roles to end were not recorded")
	}
	if scripts := sessionScripts(h.kube); len(scripts) != 2 {
		t.Fatalf("session scripts = %d, want the primary and the healthy copy only", len(scripts))
	}
}

func TestReset_ALateCopyThatCannotBeRecordedIsNotACleanSuccess(t *testing.T) {
	h, pending := lateCopyHarness(t)
	pending.fail = errors.New("store down")

	answer, err := h.svc.RotateCredentials(context.Background(), rotProject)
	if err != nil || answer == nil || answer.Password == "" {
		t.Fatalf("the new password must still be shown: %v %v", answer, err)
	}
	if !answer.OldSessionsOpen || answer.CopiesCatchingUp != 0 {
		t.Fatalf("oldSessionsOpen=%v copiesCatchingUp=%d, want true and 0", answer.OldSessionsOpen, answer.CopiesCatchingUp)
	}
}

func TestReset_APrimaryFailureShowsThePasswordAndSaysOldSessionsStayOpen(t *testing.T) {
	h, pending := lateCopyHarness(t)
	h.kube.ExecAnswerInPod = func(pod string, _ []string) (string, error) {
		if pod == rotPrimary {
			return "", errors.New("exec failed")
		}
		return "1\n", nil
	}
	answer, err := h.svc.RotateCredentials(context.Background(), rotProject)
	if err != nil || answer == nil || answer.Password == "" {
		t.Fatalf("the changed password must be shown: %v %v", answer, err)
	}
	if !answer.OldSessionsOpen {
		t.Error("a primary that could not end its sessions is not a clean success")
	}
	if rows, _ := pending.PendingSessionEnds(context.Background(), rotProject); len(rows) != 0 {
		t.Errorf("nothing is queued without a write position: %+v", rows)
	}
}

func TestReset_AHealthyCopyFailureShowsThePasswordAndSaysOldSessionsStayOpen(t *testing.T) {
	h, _ := lateCopyHarness(t)
	h.kube.ExecAnswerInPod = func(pod string, _ []string) (string, error) {
		if pod == rotPrimary {
			return lateCutoff + "\n" + rotPrimaryLSN + "\n", nil
		}
		return "", errors.New("the replica has not replayed the password change")
	}
	answer, err := h.svc.RotateCredentials(context.Background(), rotProject)
	if err != nil || answer == nil || answer.Password == "" {
		t.Fatalf("the changed password must be shown: %v %v", answer, err)
	}
	if !answer.OldSessionsOpen {
		t.Error("a healthy copy that kept its sessions is not a clean success")
	}
}

func TestReset_ARoleThatFailedStillFailsTheReset(t *testing.T) {
	h, _ := lateCopyHarness(t)
	h.verifier.accept = func(user, _ string) error {
		if user == roleAuthAdmin {
			return errors.New("rejected")
		}
		return nil
	}
	if _, err := h.svc.RotateCredentials(context.Background(), rotProject); err == nil {
		t.Fatal("a role that could not be changed is still an error")
	}
}

func TestSecondReset_MeanwhileKeepsOneRowWithTheNewerCutoffAndBothRoleSets(t *testing.T) {
	first := storage.PendingSessionEnd{ProjectID: "p", Pod: "p-3", Roles: []string{"a", "b"}, Position: "0/3000060",
		ResetAt: time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)}
	second := storage.PendingSessionEnd{ProjectID: "p", Pod: "p-3", Roles: []string{"b", "c"}, Position: "0/4000000",
		ResetAt: time.Date(2026, 12, 20, 10, 5, 0, 0, time.UTC)}
	merged := storage.MergePendingSessionEnd(first, second)
	if strings.Join(merged.Roles, ",") != "a,b,c" || merged.Position != "0/4000000" || !merged.ResetAt.Equal(second.ResetAt) {
		t.Fatalf("merged = %+v", merged)
	}
	// An older write that lands late never moves the cutoff back.
	if again := storage.MergePendingSessionEnd(merged, first); !again.ResetAt.Equal(second.ResetAt) || again.Position != "0/4000000" {
		t.Fatalf("an older reset moved the row back: %+v", again)
	}
}

// pendingFor seeds one queued late copy.
func pendingFor(h *rotationHarness, pending *pendingEnds, pod string) storage.PendingSessionEnd {
	at, _ := time.Parse(time.RFC3339Nano, lateCutoff)
	row := storage.PendingSessionEnd{ProjectID: rotProject, Pod: pod, Roles: []string{roleAuthAdmin, rotOwner}, Position: rotPrimaryLSN, ResetAt: at}
	_ = pending.SavePendingSessionEnd(context.Background(), row)
	return row
}

func sweepOnce(h *rotationHarness) error {
	inst, _ := h.store.FindByProjectID(rotProject)
	return h.svc.EndLateSessions(context.Background(), inst)
}

func TestSweep_ACopyStillNotReadyIsLeftAlone(t *testing.T) {
	h, pending := lateCopyHarness(t)
	pendingFor(h, pending, lateReplica)
	h.kube.ExecStdin = nil

	if err := sweepOnce(h); err != nil {
		t.Fatal(err)
	}
	if len(h.kube.ExecStdin) != 0 {
		t.Error("a copy that is not ready must not be waited on")
	}
	if rows, _ := pending.PendingSessionEnds(context.Background(), rotProject); len(rows) != 1 {
		t.Error("the row must stay until the copy is ready")
	}
}

func TestSweep_AReadyCopyReplaysFirstThenEndsEverySessionOfTheRoles(t *testing.T) {
	h, pending := lateCopyHarness(t)
	pendingFor(h, pending, lateReplica)
	h.setHealthy(rotPrimary, rotProject+"-postgres-2", lateReplica)
	h.kube.ExecStdin = nil

	if err := sweepOnce(h); err != nil {
		t.Fatal(err)
	}
	scripts := sessionScripts(h.kube)
	if len(scripts) != 1 {
		t.Fatalf("scripts = %d, want one on the late copy", len(scripts))
	}
	script := scripts[0]
	replay, end := strings.Index(script, "pg_last_wal_replay_lsn"), strings.Index(script, "pg_terminate_backend")
	if replay < 0 || end < 0 || replay > end || !strings.Contains(script, rotPrimaryLSN) {
		t.Errorf("the copy must replay past %s before any session ends:\n%s", rotPrimaryLSN, script)
	}
	// Until it replayed the change the copy took the old password, also after the reset: the reset's time says nothing here.
	if strings.Contains(script, "backend_start") {
		t.Errorf("a session opened after the reset with the old password must end too:\n%s", script)
	}
	if rows, _ := pending.PendingSessionEnds(context.Background(), rotProject); len(rows) != 0 {
		t.Errorf("the row must clear once the sessions ended: %+v", rows)
	}
}

func TestSweep_ACopyThatCannotReplayKeepsItsRow(t *testing.T) {
	h, pending := lateCopyHarness(t)
	pendingFor(h, pending, lateReplica)
	h.setHealthy(rotPrimary, rotProject+"-postgres-2", lateReplica)
	h.kube.ExecAnswerInPod = func(string, []string) (string, error) {
		return "", errors.New("the replica has not replayed the password change")
	}
	if err := sweepOnce(h); err == nil {
		t.Fatal("a failed end must be reported")
	}
	if rows, _ := pending.PendingSessionEnds(context.Background(), rotProject); len(rows) != 1 {
		t.Error("the row must stay for the next pass")
	}
}

func TestSweep_ARemovedCopyDropsItsRowWithoutRunningAnything(t *testing.T) {
	h, pending := lateCopyHarness(t)
	pendingFor(h, pending, lateReplica)
	h.removePod(lateReplica)
	h.kube.ExecStdin = nil

	if err := sweepOnce(h); err != nil {
		t.Fatal(err)
	}
	if len(h.kube.ExecStdin) != 0 {
		t.Error("a copy that is gone has nothing to end")
	}
	if rows, _ := pending.PendingSessionEnds(context.Background(), rotProject); len(rows) != 0 {
		t.Error("the row of a removed copy must go")
	}
}

func TestSweep_ACopyPromotedByFailoverEndsOldSessionsAfterCheckingItHasTheChange(t *testing.T) {
	h, pending := lateCopyHarness(t)
	pendingFor(h, pending, lateReplica)
	h.setPrimary(lateReplica)
	h.setHealthy(lateReplica, rotProject+"-postgres-2")
	h.kube.ExecStdin = nil

	if err := sweepOnce(h); err != nil {
		t.Fatal(err)
	}
	scripts := sessionScripts(h.kube)
	if len(scripts) != 1 || !strings.Contains(scripts[0], "pg_current_wal_lsn() >= '"+rotPrimaryLSN+"'") ||
		strings.Contains(scripts[0], "pg_last_wal_replay_lsn") || strings.Contains(scripts[0], "backend_start") || !strings.Contains(scripts[0], "pg_terminate_backend") {
		t.Fatalf("a promoted copy must prove it holds the change, not replay, then end every session of the roles:\n%v", scripts)
	}
	if rows, _ := pending.PendingSessionEnds(context.Background(), rotProject); len(rows) != 0 {
		t.Error("the row must clear")
	}
}

func TestSweep_AClusterThatCannotBeReadKeepsEveryRow(t *testing.T) {
	h, pending := lateCopyHarness(t)
	pendingFor(h, pending, lateReplica)
	delete(h.kube.CRDs, rotNamespace+"/"+rotProject+postgresClusterSuffix)
	if err := sweepOnce(h); err == nil {
		t.Fatal("an unreadable cluster is an error, never a reason to drop the row")
	}
	if rows, _ := pending.PendingSessionEnds(context.Background(), rotProject); len(rows) != 1 {
		t.Error("the row must stay")
	}
}

// A row for a project that was meanwhile reset again is newer; clearing the old one must not drop it.
func TestSweep_ARowReplacedWhileSweepingIsNotCleared(t *testing.T) {
	pending := &pendingEnds{}
	old := storage.PendingSessionEnd{ProjectID: "p", Pod: "p-3", Roles: []string{"a"}, Position: "0/1", ResetAt: time.Unix(100, 0).UTC()}
	_ = pending.SavePendingSessionEnd(context.Background(), old)
	newer := old
	newer.ResetAt = time.Unix(200, 0).UTC()
	_ = pending.SavePendingSessionEnd(context.Background(), newer)
	_ = pending.ClearPendingSessionEnd(context.Background(), "p", "p-3", old.ResetAt)
	if rows, _ := pending.PendingSessionEnds(context.Background(), "p"); len(rows) != 1 {
		t.Fatal(fmt.Sprint("the newer reset's row was cleared: ", rows))
	}
}

// Without a primary to ask for its position and its clock the late copy cannot be judged later, so the reset shows the
// new password, queues nothing and says old sessions stay open.
func TestReset_APrimaryThatCannotBeJudgedQueuesNothing(t *testing.T) {
	for name, breakIt := range map[string]func(*rotationHarness){
		"no primary reported": func(h *rotationHarness) { h.setPrimary("") },
		"cluster unreadable": func(h *rotationHarness) {
			delete(h.kube.CRDs, rotNamespace+"/"+rotProject+postgresClusterSuffix)
		},
	} {
		t.Run(name, func(t *testing.T) {
			h, pending := lateCopyHarness(t)
			breakIt(h)
			inst, err := h.store.FindByProjectID(rotProject)
			if err != nil {
				t.Fatal(err)
			}
			outcome, err := h.svc.endRoleSessions(context.Background(), inst, []string{"owner"})
			if err == nil || outcome.catchingUp != 0 {
				t.Errorf("outcome %+v, err %v; want an error and no copy counted", outcome, err)
			}
			if rows, _ := pending.PendingSessionEnds(context.Background(), rotProject); len(rows) != 0 {
				t.Errorf("queued %+v", rows)
			}
		})
	}
}

func TestPrimaryMark_RefusesAnAnswerWithoutAPositionOrAClock(t *testing.T) {
	if _, at, err := primaryMark("3\n" + lateCutoff + "\n" + rotPrimaryLSN + "\n"); err != nil || at.Format(cutoffLayout) != lateCutoff {
		t.Fatalf("a whole answer: %v %v", at, err)
	}
	for _, out := range []string{"", "3\n" + lateCutoff + "\n", rotPrimaryLSN + "\n", "soon\n" + rotPrimaryLSN + "\n"} {
		if _, _, err := primaryMark(out); err == nil {
			t.Errorf("accepted %q", out)
		}
	}
}

// A store that keeps no such rows (a single-host install) has no late copy: a reset that meets one says so, and the sweep does nothing.
func TestLateSessions_AStoreWithoutTheQueue(t *testing.T) {
	h, _ := lateCopyHarness(t)
	h.svc.store = struct{ storage.InstanceStore }{h.store}
	if projects, err := h.svc.ProjectsWithLateSessions(context.Background()); err != nil || len(projects) != 0 {
		t.Errorf("projects %v, %v", projects, err)
	}
	if err := sweepOnce(h); err != nil {
		t.Errorf("sweep: %v", err)
	}
	if err := h.svc.queueLateCopy(context.Background(), storage.PendingSessionEnd{}); err == nil {
		t.Error("a copy that cannot be queued was reported as queued")
	}
}

func TestLateSessions_ListsTheProjectsAndSkipsOneWithNothingQueued(t *testing.T) {
	h, pending := lateCopyHarness(t)
	if err := sweepOnce(h); err != nil || len(sessionScripts(h.kube)) != 0 {
		t.Fatalf("nothing queued: %v, %d scripts", err, len(sessionScripts(h.kube)))
	}
	if err := pending.SavePendingSessionEnd(context.Background(), pendingFor(h, pending, lateReplica)); err != nil {
		t.Fatal(err)
	}
	if projects, err := h.svc.ProjectsWithLateSessions(context.Background()); err != nil || len(projects) != 1 || projects[0] != rotProject {
		t.Errorf("projects %v, %v", projects, err)
	}
}
