//go:build livesessions

package service

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// Bug 58 on a real CloudNativePG cluster. Needs a k3d cluster with the operator and a three-copy Cluster
// b58-postgres (database app, owner app) in namespace bug58-lab; KUBECONFIG names it and liveNode is its k3d node container.
// Give the Cluster spec.probes.liveness.failureThreshold 60, or kubelet restarts the copy while its manager is stopped.
//
//	go test ./internal/service -tags=livesessions -run TestLiveLateCopyReset -v -count=1 -timeout 15m

const (
	liveNS      = "bug58-lab"
	liveProject = "b58"
	liveNode    = "k3d-bug58-server-0"
)

func liveKubectl(t *testing.T, args ...string) string {
	t.Helper()
	out, err := exec.Command("kubectl", args...).CombinedOutput()
	if err != nil {
		t.Fatalf("kubectl %s: %v: %s", strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(string(out))
}

// liveVerifier opens the database as the role, from the primary's own pod, the way a client would.
type liveVerifier struct{ kube k8s.KubeClient }

func (v liveVerifier) VerifyRole(ctx context.Context, inst *domain.DatabaseInstance, username, password, _ string) error {
	_, err := v.kube.ExecInPodStdin(ctx, inst.Namespace, liveProject+"-postgres-1", "postgres",
		[]string{"env", "PGPASSWORD=" + password, "psql", "-h", "127.0.0.1", "-U", username, "-d", "app", "-tAc", "select 1"}, "")
	return err
}

// openSession holds a session as app with password on pod, named by application_name, until the test ends.
func liveOpenSession(t *testing.T, pod, password, name string) {
	t.Helper()
	cmd := exec.Command("kubectl", "-n", liveNS, "exec", pod, "-c", "postgres", "--", "env", "PGPASSWORD="+password, "PGAPPNAME="+name,
		"psql", "-h", "127.0.0.1", "-U", "app", "-d", "app", "-tAc", "select pg_sleep(3000)")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill() })
	liveWaitFor(t, "session "+name+" on "+pod, 30*time.Second, func() bool { return liveSessionCount(t, pod, name) == 1 })
}

func liveSessionCount(t *testing.T, pod, name string) int {
	t.Helper()
	out := liveKubectl(t, "-n", liveNS, "exec", pod, "-c", "postgres", "--", "psql", "-U", "postgres", "-d", "postgres", "-tAc",
		fmt.Sprintf("select count(*) from pg_stat_activity where usename='app' and application_name='%s'", name))
	n, err := strconv.Atoi(out)
	if err != nil {
		t.Fatalf("session count %q: %v", out, err)
	}
	return n
}

func liveWaitFor(t *testing.T, what string, within time.Duration, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(within)
	for time.Now().Before(deadline) {
		if ok() {
			return
		}
		time.Sleep(time.Second)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func liveHealthy(t *testing.T) string {
	return liveKubectl(t, "-n", liveNS, "get", "cluster", liveProject+"-postgres", "-o", "jsonpath={.status.instancesStatus.healthy}")
}

// managerPID is the host pid of a pod's instance manager, found by the pod's cgroup.
func liveManagerPID(t *testing.T, pod string) string {
	uid := liveKubectl(t, "-n", liveNS, "get", "pod", pod, "-o", "jsonpath={.metadata.uid}")
	script := fmt.Sprintf(`for p in $(ps | grep 'manager instance run' | grep -v grep | awk '{print $1}'); do grep -q %s /proc/$p/cgroup && echo $p; done`, uid)
	out, err := exec.Command("docker", "exec", liveNode, "sh", "-c", script).CombinedOutput()
	// the loop's status is that of its last pid, so only an empty answer is a failure
	if strings.TrimSpace(string(out)) == "" {
		t.Fatalf("no instance manager for %s: %v %s", pod, err, out)
	}
	return strings.TrimSpace(string(out))
}

func liveSignal(t *testing.T, sig, pid string) {
	t.Helper()
	if out, err := exec.Command("docker", "exec", liveNode, "kill", "-"+sig, pid).CombinedOutput(); err != nil {
		t.Fatalf("kill -%s %s: %v %s", sig, pid, err, out)
	}
}

// liveReplay pauses or resumes the replay of the primary's changes on a copy.
func liveReplay(t *testing.T, pod, verb string) {
	t.Helper()
	liveKubectl(t, "-n", liveNS, "exec", pod, "-c", "postgres", "--", "psql", "-U", "postgres", "-d", "postgres", "-tAc", "select pg_wal_replay_"+verb+"()")
}

func TestLiveLateCopyReset(t *testing.T) {
	if os.Getenv("KUBECONFIG") == "" {
		t.Skip("KUBECONFIG names the k3d cluster")
	}
	ctx := context.Background()
	kube, err := k8s.NewClient()
	if err != nil {
		t.Fatal(err)
	}
	late := liveProject + "-postgres-3"
	ownerSecret := liveKubectl(t, "-n", liveNS, "get", "secret", liveProject+"-postgres-app", "-o", "jsonpath={.data.password}")
	oldPassword := strings.TrimSpace(func() string {
		out, _ := exec.Command("sh", "-c", "echo "+ownerSecret+" | base64 -d").Output()
		return string(out)
	}())

	fs, err := storage.NewFileSystemStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	port := 5432
	inst := &domain.DatabaseInstance{ProjectID: liveProject, OrgID: "org1", Namespace: liveNS, DBType: domain.PostgreSQL, Tier: domain.Free,
		Status: "ACTIVE", Host: liveProject + "-postgres-rw", Port: &port, DatabaseName: "app", Username: "app", Password: oldPassword,
		SSLMode: "require", Infra: domain.NewInfraNames(liveProject)}
	if err := fs.Create(inst); err != nil {
		t.Fatal(err)
	}
	pending := &pendingEnds{InstanceStore: fs}
	vault := newFakeVault()
	vault.data["projects/"+liveProject+"/credentials/admin"] = map[string]string{"host": inst.Host, "port": "5432", "database": "app", "username": "app", "password": oldPassword}
	svc := NewProvisioningService(pending, nil, kube)
	svc.SetVault(vault)
	svc.SetCredentialVerifier(liveVerifier{kube: kube})

	liveWaitFor(t, "three healthy copies", 2*time.Minute, func() bool { return strings.Count(liveHealthy(t), liveProject+"-postgres-") == 3 })

	// Leftovers of an earlier aborted run would be counted as this run's sessions.
	for _, pod := range []string{"1", "2", "3"} {
		liveKubectl(t, "-n", liveNS, "exec", liveProject+"-postgres-"+pod, "-c", "postgres", "--", "psql", "-U", "postgres", "-d", "postgres", "-tAc",
			"select count(pg_terminate_backend(pid)) from pg_stat_activity where usename='app' and pid <> pg_backend_pid()")
	}

	// 1. A session on the copy with the old password, and one on the primary.
	liveOpenSession(t, late, oldPassword, "old-on-copy")
	liveOpenSession(t, liveProject+"-postgres-1", oldPassword, "old-on-primary")
	t.Log("opened old-password sessions on the copy and on the primary")

	// 2. Make the copy not ready without touching its Postgres: stop its instance manager.
	pid := liveManagerPID(t, late)
	liveSignal(t, "STOP", pid)
	resumed := false
	t.Cleanup(func() {
		if !resumed {
			liveSignal(t, "CONT", pid)
		}
	})
	liveWaitFor(t, late+" to leave the healthy list", 2*time.Minute, func() bool { return !strings.Contains(liveHealthy(t), late) })
	t.Logf("copy not ready; healthy = %s", liveHealthy(t))

	// The copy falls behind too, so it does not learn the new password until replay resumes.
	liveReplay(t, late, "pause")
	replaying := false
	t.Cleanup(func() {
		if !replaying {
			liveReplay(t, late, "resume")
		}
	})

	// 3. Reset: it succeeds, shows the new password and says a copy is catching up.
	started := time.Now()
	answer, err := svc.RotateCredentials(ctx, liveProject)
	t.Logf("reset took %s", time.Since(started).Round(time.Millisecond))
	// Resume the copy at once: kubelet restarts a container whose instance manager stays stopped for about a minute.
	liveSignal(t, "CONT", pid)
	resumed = true
	if err != nil {
		t.Fatalf("reset failed: %v", err)
	}
	if answer.Password == "" || answer.Password == oldPassword || answer.CopiesCatchingUp != 1 || answer.OldSessionsOpen {
		t.Fatalf("answer: password set=%v changed=%v copiesCatchingUp=%d oldSessionsOpen=%v", answer.Password != "", answer.Password != oldPassword, answer.CopiesCatchingUp, answer.OldSessionsOpen)
	}
	t.Logf("reset answered: new password shown (%d chars), copiesCatchingUp=%d, oldSessionsOpen=%v", len(answer.Password), answer.CopiesCatchingUp, answer.OldSessionsOpen)
	if n := liveSessionCount(t, liveProject+"-postgres-1", "old-on-primary"); n != 0 {
		t.Errorf("the old session on the primary survived the reset")
	}
	rows, _ := pending.PendingSessionEnds(ctx, liveProject)
	if len(rows) != 1 || rows[0].Pod != late {
		t.Fatalf("pending = %+v", rows)
	}
	t.Logf("queued: %s roles=%v position=%s cutoff=%s", rows[0].Pod, rows[0].Roles, rows[0].Position, rows[0].ResetAt.Format(time.RFC3339Nano))

	// The copy still takes the old password after the reset; that session must not outlive the sweep.
	liveOpenSession(t, late, oldPassword, "old-after-reset")
	t.Log("the copy let the old password in after the reset")

	// 4. Bring the copy back; once it replayed the change, the new password opens it.
	liveReplay(t, late, "resume")
	replaying = true
	liveWaitFor(t, late+" healthy again", 2*time.Minute, func() bool { return strings.Contains(liveHealthy(t), late) })
	liveWaitFor(t, "the new password to open the copy", 2*time.Minute, func() bool {
		_, err := exec.Command("kubectl", "-n", liveNS, "exec", late, "-c", "postgres", "--", "env", "PGPASSWORD="+answer.Password,
			"psql", "-h", "127.0.0.1", "-U", "app", "-d", "app", "-tAc", "select 1").CombinedOutput()
		return err == nil
	})
	if n := liveSessionCount(t, late, "old-on-copy"); n != 1 {
		t.Fatalf("the old session on the copy ended before the sweep ran: %d", n)
	}
	t.Log("copy is ready and replayed; both old sessions are still there")

	// 5. The real loop (leader, project lease, 3 s tick) now ends both old sessions.
	reconciler := NewCopiesReconciler(CopiesReconcilerConfig{Instances: pending, Kube: kube, Claimer: svc, LateSessions: svc,
		CopiesOn: func(context.Context) bool { return false }, LateEvery: 3 * time.Second})
	stop := reconciler.Start(ctx, copiesLeader{leads: true}, time.Hour)
	defer stop()
	liveWaitFor(t, "the old session on the copy to end", 90*time.Second, func() bool { return liveSessionCount(t, late, "old-on-copy") == 0 })
	liveWaitFor(t, "the old session opened after the reset to end", 20*time.Second, func() bool { return liveSessionCount(t, late, "old-after-reset") == 0 })
	liveWaitFor(t, "the row to clear", 30*time.Second, func() bool {
		rows, _ := pending.PendingSessionEnds(ctx, liveProject)
		return len(rows) == 0
	})
	// With the row gone nothing is cut any more: a session opened with the new password stays.
	liveOpenSession(t, late, answer.Password, "new-on-copy")
	time.Sleep(8 * time.Second)
	if n := liveSessionCount(t, late, "new-on-copy"); n != 1 {
		t.Fatalf("a session opened after the sweep was cut: %d", n)
	}
	t.Log("both old sessions on the copy ended; row cleared; a new-password session stays")
}
