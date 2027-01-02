//go:build integration

package service

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// Bug 58, MySQL part, on a real MOCO cluster (bug58m k3d): a reset while the copies of a database fill is refused at
// once with nothing changed and logins still working; once the copies are ready, and with one of three down, it
// succeeds. Needs cert-manager and MOCO:
//
//	MOCO_IT_KUBECONFIG=... [MOCO_IT_DOUBLINGS=3] go test -tags=integration ./internal/service/ -run TestMOCOReset -v -timeout 60m
type resetLab struct {
	t       *testing.T
	kubecfg string
	client  *k8s.Client
	mysql   *provisioner.MySQLProvisioner
	svc     *ProvisioningService
	inst    *domain.DatabaseInstance
	project string
	vault   *fakeVault
	started time.Time
}

// podVerifier proves a password by a new TCP login on the primary, from inside its pod: a login that waits behind a
// lock fails after the cap, exactly as a customer's would.
type podVerifier struct{ lab *resetLab }

func (v podVerifier) VerifyRole(ctx context.Context, inst *domain.DatabaseInstance, username, password, _ string) error {
	cluster, err := v.lab.client.GetCRD(ctx, k8s.MOCOClusterGVR, inst.Namespace, k8s.MySQLClusterName(domain.NewInfraNames(inst.ProjectID)))
	if err != nil {
		return err
	}
	_, err = v.lab.client.ExecInPod(ctx, inst.Namespace, k8s.MySQLPrimaryPod(cluster), provisioner.MOCOMySQLContainer,
		[]string{"timeout", "6", "mysql", "-h127.0.0.1", "-u" + username, "-p" + password, "--ssl-mode=REQUIRED", "--batch", "--skip-column-names", "-e", "SELECT 1"})
	if err != nil {
		return fmt.Errorf("login as %s: %w", username, err)
	}
	return nil
}

// fooledProbe answers the commit probe as if all were well, whatever the primary says: the state of a check that
// passed a moment before a copy dropped.
type fooledProbe struct{ k8s.KubeClient }

func (f fooledProbe) ExecInPod(ctx context.Context, namespace, pod, container string, cmd []string) (string, error) {
	if strings.Contains(strings.Join(cmd, " "), "Rpl_semi_sync_master_clients") {
		return "rpl_semi_sync_master_enabled\tON\nrpl_semi_sync_master_wait_for_slave_count\t1\nRpl_semi_sync_master_clients\t1\n", nil
	}
	return f.KubeClient.ExecInPod(ctx, namespace, pod, container, cmd)
}

func (lab *resetLab) logf(format string, args ...any) {
	lab.t.Helper()
	lab.t.Logf("t+%5.1fs  "+format, append([]any{time.Since(lab.started).Seconds()}, args...)...)
}

func newResetLab(t *testing.T, fool bool) *resetLab {
	t.Helper()
	kubecfg := os.Getenv("MOCO_IT_KUBECONFIG")
	if kubecfg == "" {
		t.Skip("MOCO_IT_KUBECONFIG is not set")
	}
	raw, err := k8s.NewClientWith(k8s.ClientOptions{KubeconfigPath: kubecfg})
	if err != nil {
		t.Fatal(err)
	}
	client := raw.WithProjectAccess(k8s.ProjectAccess{ClusterRole: "cluster-admin", ServiceAccount: "default", Namespace: "default"})
	lab := &resetLab{t: t, kubecfg: kubecfg, client: client, vault: newFakeVault(), started: time.Now(),
		project: fmt.Sprintf("it58-%d", time.Now().UnixNano()%1_000_000)}
	var kube k8s.KubeClient = client
	if fool {
		kube = fooledProbe{client}
	}
	lab.mysql = provisioner.NewMySQLProvisioner(kube)
	namespace := "org1-" + lab.project
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("kept %s to inspect", namespace)
			return
		}
		_ = client.DeleteNamespace(context.Background(), namespace)
	})
	plan := config.TierConfig{Instances: 1, StorageSize: "10Gi", CPU: "0.5", Memory: "1Gi"}
	result, err := lab.mysql.Provision(context.Background(), domain.ProvisioningRequest{ProjectName: lab.project, OrgID: "org1",
		DBType: domain.MySQL, DatabaseName: "app", MySQLVersion: config.DefaultMySQLVersion()}, plan, func(domain.ProvisioningStage) {})
	if err != nil {
		t.Fatalf("Provision: %v", err)
	}
	store, _ := storage.NewFileSystemStore(t.TempDir())
	port := 3306
	lab.inst = &domain.DatabaseInstance{ProjectID: lab.project, OrgID: "org1", Namespace: result.Namespace, DBType: domain.MySQL,
		DeploymentMode: domain.ModeK8s, Status: string(domain.StatusActive), Tier: domain.Standard, Host: result.Host, Port: &port,
		DatabaseName: "app", Username: roleAdmin, Infra: domain.NewInfraNames(lab.project)}
	if err := store.Create(lab.inst); err != nil {
		t.Fatal(err)
	}
	lab.svc = NewProvisioningService(store, provisioner.NewFactory(lab.mysql), kube)
	lab.svc.SetVault(lab.vault)
	lab.svc.SetCredentialVerifier(podVerifier{lab})
	lab.fileLogins(t)
	return lab
}

// fileLogins creates the platform users through the real provisioner and files them in the (fake) vault.
func (lab *resetLab) fileLogins(t *testing.T) {
	t.Helper()
	ctx := context.Background()
	passwords := provisioner.MySQLPasswords{Admin: "adm-" + lab.project, App: "app-" + lab.project, AuthAdmin: "auth-" + lab.project, Watcher: "wat-" + lab.project}
	if err := lab.mysql.EnsurePlatformUsers(ctx, lab.inst.Namespace, lab.project, "app", passwords); err != nil {
		t.Fatalf("EnsurePlatformUsers: %v", err)
	}
	ca, err := lab.mysql.ServerCA(ctx, lab.inst.Namespace, lab.project)
	if err != nil {
		t.Fatalf("ServerCA: %v", err)
	}
	for role, password := range map[string]string{roleAdmin: passwords.Admin, roleApp: passwords.App, roleAuthAdmin: passwords.AuthAdmin, roleWatcher: passwords.Watcher} {
		if err := lab.vault.Put(vaultCredentialPath(lab.project, role), mysqlCredentialRecord(lab.inst, role, password, ca)); err != nil {
			t.Fatal(err)
		}
	}
}

// admin runs statements on the primary as MOCO's admin, over the socket, and commits.
func (lab *resetLab) admin(ctx context.Context, pod string, timeout time.Duration, statements string) (string, error) {
	return lab.client.ExecInPodStdin(ctx, lab.inst.Namespace, pod, provisioner.MOCOMySQLContainer,
		[]string{"timeout", strconv.Itoa(int(timeout.Seconds())), "mysql", "--defaults-extra-file=" + provisioner.MOCOAdminDefaultsFile, "--batch", "--skip-column-names"},
		statements+";\nCOMMIT;\n")
}

func (lab *resetLab) primaryPod(ctx context.Context) string {
	cluster, err := lab.client.GetCRD(ctx, k8s.MOCOClusterGVR, lab.inst.Namespace, k8s.MySQLClusterName(domain.NewInfraNames(lab.project)))
	if err != nil {
		lab.t.Fatal(err)
	}
	return k8s.MySQLPrimaryPod(cluster)
}

// load grows the data to about 180 MB * 2^doublings.
func (lab *resetLab) load(ctx context.Context, doublings int) {
	lab.t.Helper()
	pod := lab.primaryPod(ctx)
	statements := []string{"CREATE TABLE app.t (id BIGINT AUTO_INCREMENT PRIMARY KEY, a VARCHAR(255), b BLOB)",
		"SET SESSION cte_max_recursion_depth=100000; INSERT INTO app.t(a,b) WITH RECURSIVE s(n) AS (SELECT 1 UNION ALL SELECT n+1 FROM s WHERE n<20000) SELECT md5(rand()), repeat(md5(rand()),30) FROM s"}
	for i := 0; i < 3+doublings; i++ {
		statements = append(statements, "INSERT INTO app.t(a,b) SELECT md5(rand()), b FROM app.t")
	}
	for _, statement := range statements {
		if _, err := lab.admin(ctx, pod, 900, statement); err != nil {
			lab.t.Fatalf("load: %v", err)
		}
	}
	size, _ := lab.admin(ctx, pod, 120, "ANALYZE TABLE app.t; SELECT ROUND(data_length/1048576) FROM information_schema.tables WHERE table_schema='app' AND table_name='t'")
	lab.logf("data loaded: %s MB", lastSQLRow(size))
}

func lastSQLRow(out string) string {
	lines := strings.Split(strings.TrimSpace(out), "\n")
	return lines[len(lines)-1]
}

// semiSync reads the primary's semi-sync variables raw, not through the check under test.
func (lab *resetLab) semiSync(ctx context.Context) (enabled string, clients int) {
	out, err := lab.admin(ctx, lab.primaryPod(ctx), 20, "SELECT variable_value FROM performance_schema.global_variables WHERE variable_name='rpl_semi_sync_master_enabled' UNION ALL SELECT variable_value FROM performance_schema.global_status WHERE variable_name='Rpl_semi_sync_master_clients'")
	if err != nil {
		return "unreadable", -1
	}
	parts := strings.Fields(out)
	if len(parts) < 2 {
		return "unreadable", -1
	}
	clients, _ = strconv.Atoi(parts[1])
	return parts[0], clients
}

func (lab *resetLab) grow(ctx context.Context) {
	cluster, err := lab.client.GetCRD(ctx, k8s.MOCOClusterGVR, lab.inst.Namespace, k8s.MySQLClusterName(domain.NewInfraNames(lab.project)))
	if err != nil {
		lab.t.Fatal(err)
	}
	next, err := k8s.WithMySQLCopies(cluster, 3)
	if err != nil {
		lab.t.Fatal(err)
	}
	if err := lab.client.UpdateCRD(ctx, k8s.MOCOClusterGVR, lab.inst.Namespace, next); err != nil {
		lab.t.Fatal(err)
	}
	lab.logf("grow 1 -> 3 requested")
}

// waitFor polls until done returns true or the limit passes.
func (lab *resetLab) waitFor(what string, limit time.Duration, done func() bool) time.Duration {
	lab.t.Helper()
	begin := time.Now()
	for !done() {
		if time.Since(begin) > limit {
			lab.t.Fatalf("gave up waiting for %s after %s", what, limit)
		}
		time.Sleep(time.Second)
	}
	return time.Since(begin)
}

func (lab *resetLab) healthy(ctx context.Context) bool {
	cluster, err := lab.client.GetCRD(ctx, k8s.MOCOClusterGVR, lab.inst.Namespace, k8s.MySQLClusterName(domain.NewInfraNames(lab.project)))
	return err == nil && k8s.MySQLClusterHealthy(cluster) && k8s.MySQLClusterRolledOut(cluster)
}

func (lab *resetLab) ownerPasswords() map[string]string {
	out := map[string]string{}
	for _, role := range []string{roleAdmin, roleApp, roleAuthAdmin} {
		record, _ := lab.vault.Get(vaultCredentialPath(lab.project, role))
		out[role] = record["password"]
	}
	return out
}

func (lab *resetLab) opens(ctx context.Context, user, password string) bool {
	return podVerifier{lab}.VerifyRole(ctx, lab.inst, user, password, "") == nil
}

func (lab *resetLab) requireLogin(ctx context.Context, user, password string, want bool, why string) {
	lab.t.Helper()
	begin := time.Now()
	ok := lab.opens(ctx, user, password)
	lab.logf("%s: login as %s ok=%v in %s", why, user, ok, time.Since(begin).Round(100*time.Millisecond))
	if ok != want {
		lab.t.Fatalf("%s: login as %s ok=%v, want %v", why, user, ok, want)
	}
}

func TestMOCOResetIsRefusedWhileTheCopiesFillAndWorksOnceTheyAreReady(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 55*time.Minute)
	defer cancel()
	lab := newResetLab(t, false)
	doublings, _ := strconv.Atoi(os.Getenv("MOCO_IT_DOUBLINGS"))
	lab.load(ctx, doublings)

	// Control: one copy, no semi-sync, the reset works.
	if _, err := lab.svc.RotateCredentials(ctx, lab.project); err != nil {
		t.Fatalf("reset with one copy: %v", err)
	}
	lab.logf("control: reset with one copy succeeded")

	lab.refuseWhileTheCopiesFill(ctx)

	lab.waitFor("every copy ready and the pods restarted", 15*time.Minute, func() bool { return lab.healthy(ctx) })
	lab.logf("the cluster reports Healthy and rolled out")
	lab.resetAndProve(ctx, "after the copies are ready")

	// One of three copies down: the primary still commits (it waits for one), so the reset must work.
	// MOCO restarts the pods once all three are ready (the primary last), so the copy to drop is chosen after that.
	primary := lab.primaryPod(ctx)
	victim := k8s.MySQLPodName(domain.NewInfraNames(lab.project), 2)
	if victim == primary {
		victim = k8s.MySQLPodName(domain.NewInfraNames(lab.project), 1)
	}
	lab.takeCopyDown(ctx, victim)
	lab.resetAndProve(ctx, "with one copy down")
}

// takeCopyDown keeps one copy down: its node is cordoned and its pod removed, so the pod stays Pending. The primary
// goes on counting the copy as connected for a while (it learns of a vanished peer only when a send fails: checked
// on MySQL 8.4.10, the count lagged by 30 s and more), so only the pod's state is waited for, not the count.
func (lab *resetLab) takeCopyDown(ctx context.Context, pod string) {
	lab.t.Helper()
	kubectl := func(args ...string) string {
		out, err := exec.Command("kubectl", append([]string{"--kubeconfig", lab.kubecfg}, args...)...).CombinedOutput()
		if err != nil {
			lab.t.Fatalf("kubectl %v: %v: %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	node := kubectl("-n", lab.inst.Namespace, "get", "pod", pod, "-o", "jsonpath={.spec.nodeName}")
	kubectl("cordon", node)
	lab.t.Cleanup(func() { _ = exec.Command("kubectl", "--kubeconfig", lab.kubecfg, "uncordon", node).Run() })
	kubectl("-n", lab.inst.Namespace, "delete", "pod", pod, "--grace-period=0", "--force", "--wait=false")
	lab.waitFor(pod+" to be down", 2*time.Minute, func() bool {
		return kubectl("-n", lab.inst.Namespace, "get", "pod", pod, "--ignore-not-found", "-o", "jsonpath={.status.phase}") != "Running"
	})
	_, clients := lab.semiSync(ctx)
	lab.logf("%s is down (its node %s is cordoned): the primary still counts %d connected, cluster Healthy=%v", pod, node, clients, lab.healthy(ctx))
}

// refuseWhileTheCopiesFill grows the database and, until the first copy connects, resets again and again: each must
// be refused at once with nothing written, while new logins keep working. It returns the passwords on record.
func (lab *resetLab) refuseWhileTheCopiesFill(ctx context.Context) map[string]string {
	lab.grow(ctx)
	pauseStart := time.Now()
	lab.waitFor("semi-sync on at the primary", 3*time.Minute, func() bool { enabled, _ := lab.semiSync(ctx); return enabled == "ON" })
	lab.logf("the primary now waits for copies; first copy not connected")
	before, entries := lab.ownerPasswords(), len(lab.vault.all())
	refusals, slowest := 0, time.Duration(0)
	for {
		enabled, clients := lab.semiSync(ctx)
		if enabled == "ON" && clients >= 1 {
			break
		}
		begin := time.Now()
		creds, err := lab.svc.RotateCredentials(ctx, lab.project)
		took := time.Since(begin)
		if !errors.Is(err, ErrCopiesNotReady) || creds != nil {
			lab.t.Fatalf("reset while the copies fill (clients=%d): creds=%v err=%v", clients, creds, err)
		}
		slowest = max(slowest, took)
		if refusals++; refusals == 1 {
			lab.logf("reset refused after %s: %v", took.Round(time.Millisecond), err)
			lab.requireLogin(ctx, roleApp, before[roleApp], true, "while the copies fill")
		}
		if !maps.Equal(lab.ownerPasswords(), before) || len(lab.vault.all()) != entries {
			lab.t.Fatalf("the vault changed during a refused reset")
		}
		time.Sleep(2 * time.Second)
	}
	lab.logf("write pause (semi-sync on until the first copy connects) lasted %s; %d resets refused, slowest answer %s",
		time.Since(pauseStart).Round(time.Second), refusals, slowest.Round(time.Millisecond))
	if refusals == 0 {
		lab.t.Fatal("the pause was too short to try a reset in it")
	}
	if slowest > 10*time.Second {
		lab.t.Errorf("a refusal took %s, it must be at once", slowest)
	}
	return before
}

// resetAndProve resets and proves, by new logins, that every new password opens and no old one does.
func (lab *resetLab) resetAndProve(ctx context.Context, when string) {
	lab.t.Helper()
	before := lab.ownerPasswords()
	if _, err := lab.svc.RotateCredentials(ctx, lab.project); err != nil {
		lab.t.Fatalf("reset %s: %v", when, err)
	}
	after := lab.ownerPasswords()
	for _, role := range []string{roleAdmin, roleApp, roleAuthAdmin} {
		lab.requireLogin(ctx, role, after[role], true, "new password "+when)
		lab.requireLogin(ctx, role, before[role], false, "old password "+when)
	}
}

// The race: the check passes, then the primary has no copy to confirm with, and the ALTER USER is sent into the wait.
// Our call must give up on its own; the state is the new password pending; and a retry finishes it.
func TestMOCOResetStatementSentIntoAPausedPrimaryGivesUpAndARetryFinishesIt(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 55*time.Minute)
	defer cancel()
	lab := newResetLab(t, true)
	lab.mysql.SetStatementTimeout(20 * time.Second)
	doublings, _ := strconv.Atoi(os.Getenv("MOCO_IT_DOUBLINGS"))
	lab.load(ctx, doublings)
	lab.grow(ctx)
	lab.waitFor("semi-sync on at the primary", 3*time.Minute, func() bool { enabled, _ := lab.semiSync(ctx); return enabled == "ON" })
	recorded := lab.ownerPasswords()

	begin := time.Now()
	_, err := lab.svc.RotateCredentials(ctx, lab.project)
	lab.logf("reset sent into the paused primary returned after %s: %v", time.Since(begin).Round(time.Second), err)
	if !errors.Is(err, provisioner.ErrStatementUnconfirmed) {
		t.Fatalf("err = %v, want ErrStatementUnconfirmed", err)
	}
	if time.Since(begin) > 2*time.Minute {
		t.Errorf("the call did not give up in time")
	}
	pending, perr := lab.vault.Get(vaultPendingCredentialPath(lab.project, roleAuthAdmin))
	if perr != nil || pending["password"] == "" {
		t.Fatalf("no pending record: %v", perr)
	}
	if lab.ownerPasswords()[roleAuthAdmin] != recorded[roleAuthAdmin] {
		t.Fatalf("the recorded password changed before it was proved")
	}
	lab.logf("state: recorded password kept, new password pending")

	// Whatever the server does next, record when logins work again and with which password.
	var which string
	took := lab.waitFor("logins to work again", 12*time.Minute, func() bool {
		if lab.opens(ctx, roleAuthAdmin, pending["password"]) {
			which = "the pending (new) password"
			return true
		}
		if lab.opens(ctx, roleAuthAdmin, recorded[roleAuthAdmin]) {
			which = "the recorded (old) password"
			return true
		}
		return false
	})
	lab.logf("logins work again %s after the call gave up, with %s", took.Round(time.Second), which)

	// The retry, through the real check, once the copies are ready.
	lab.mysql.SetStatementTimeout(30 * time.Second)
	lab.svc.factory = provisioner.NewFactory(provisioner.NewMySQLProvisioner(lab.client))
	lab.waitFor("every copy ready", 15*time.Minute, func() bool { return lab.healthy(ctx) })
	if _, err := lab.svc.RotateCredentials(ctx, lab.project); err != nil {
		t.Fatalf("the retry: %v", err)
	}
	after := lab.ownerPasswords()
	lab.requireLogin(ctx, roleAuthAdmin, after[roleAuthAdmin], true, "after the retry")
	if _, left := lab.vault.filed(vaultPendingCredentialPath(lab.project, roleAuthAdmin)); left {
		t.Errorf("pending record left behind")
	}
}
