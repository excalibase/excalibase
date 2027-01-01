//go:build integration

package service

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// EXC-1293 on a real operator: a database restored in place is loaded with the logins of the backup's time and
// stays out of every Service until they match the records again, also when the restoring process stops.
//
// Run as TestMOCOShippedBinlogsReachPastTheLastBackup is, with kubectl on the path. MOCO_IT_INSTANCES is the
// number of copies (1), MOCO_IT_SCENARIOS a comma list of the ones to run (all).

const (
	shutOld     = "Old-pass-1x"
	shutMid     = "Mid-pass-2x"
	shutCurrent = "Current-pass-3x"
)

// shutProjects stands in for the platform: the filed password is shutCurrent.
type shutProjects struct {
	lab       *mocoLab
	instances storage.InstanceStore
	// failOnce fails the next ReapplyAccess, after the restore.
	failOnce error
}

func (p *shutProjects) HoldForInPlaceRestore(ctx context.Context, id string) (*domain.DatabaseInstance, func(), error) {
	noteLease(ctx, func(context.Context) bool { return true })
	inst, err := p.instances.FindByProjectID(id)
	return inst, func() {}, err
}
func (p *shutProjects) Claim(context.Context, string, ProjectOperation) (func(), bool, error) {
	return func() {}, true, nil
}
func (p *shutProjects) StopReplication(context.Context, *domain.DatabaseInstance) error { return nil }
func (p *shutProjects) RestartReplication(context.Context, *domain.DatabaseInstance) error {
	return nil
}
func (p *shutProjects) EndAppSignIns(context.Context, *domain.DatabaseInstance) error { return nil }
func (p *shutProjects) AnnounceDatabaseReplaced(context.Context, string)              {}

func (p *shutProjects) ReapplyAccess(ctx context.Context, inst *domain.DatabaseInstance) error {
	if err := p.failOnce; err != nil {
		p.failOnce = nil
		return err
	}
	_, err := p.lab.mysql.RunAccessSQL(ctx, inst.Namespace, inst.ProjectID,
		"ALTER USER 'cust'@'%' IDENTIFIED BY '"+shutCurrent+"';\n")
	return err
}

func (p *shutProjects) Probe(ctx context.Context, id string) error {
	_, err := p.lab.mysql.RunAccessSQL(ctx, p.lab.namespace, id, "SELECT 1;\n")
	return err
}

type shutRun struct {
	lab      *mocoLab
	projects *shutProjects
	restorer *InPlaceRestore
	point    time.Time
	kube     string
}

func (r *shutRun) kubectl(t *testing.T, stdin string, args ...string) string {
	t.Helper()
	cmd := exec.Command("kubectl", append([]string{"--kubeconfig", r.kube, "-n", r.lab.namespace}, args...)...)
	cmd.Stdin = strings.NewReader(stdin)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("kubectl %v: %v: %s", args, err, out)
	}
	return string(out)
}

// startProber logs in, from a pod beside the database, with each password over each way in, without a pause
// longer than the client's own, and writes a row with every login it is given.
func (r *shutRun) startProber(t *testing.T) {
	t.Helper()
	cluster := "moco-" + k8s.MySQLClusterName(r.lab.inst.Infra)
	image := strings.TrimSpace(r.kubectl(t, "", "get", "pod", cluster+"-0", "-o", `jsonpath={.spec.containers[?(@.name=="mysqld")].image}`))
	script := fmt.Sprintf(`probe() {
  while true; do
    out=$(MYSQL_PWD=$3 timeout 4 mysql -h $2 -ucust --connect-timeout=2 -N -e "SELECT 'IN'" 2>&1)
    case "$out" in
      *IN) w=$(MYSQL_PWD=$3 timeout 4 mysql -h $2 -ucust --connect-timeout=2 -e "INSERT INTO app.probe(who) VALUES('$1-$4'); COMMIT" 2>&1) && res=WROTE || res=IN ;;
      *"ERROR 1045"*) res=DENIED ;;
      *) res=SHUT ;;
    esac
    echo "$(date +%%s) $1 $4 $res"
    sleep 0.3
  done
}
for p in old:%s mid:%s current:%s; do
  probe primary %s-primary ${p#*:} ${p%%%%:*} &
  probe replica %s-replica ${p#*:} ${p%%%%:*} &
  probe podaddr %s-0.%s ${p#*:} ${p%%%%:*} &
done
wait
`, shutOld, shutMid, shutCurrent, cluster, cluster, cluster, cluster)
	manifest := fmt.Sprintf(`apiVersion: v1
kind: Pod
metadata: {name: prober, labels: {app: prober}}
spec:
  restartPolicy: Never
  terminationGracePeriodSeconds: 1
  containers:
  - name: prober
    image: %s
    command: ["bash", "-c", "echo %s | base64 -d | bash"]
    resources: {requests: {cpu: 50m, memory: 128Mi}, limits: {cpu: "1", memory: 512Mi}}
`, image, base64.StdEncoding.EncodeToString([]byte(script)))
	r.kubectl(t, manifest, "apply", "-f", "-")
	r.kubectl(t, "", "wait", "pod/prober", "--for=condition=Ready", "--timeout=180s")
}

// probed is what the prober saw of one way in with one password.
type probed struct {
	results     map[string]int
	first, last int64
}

func (p *probed) accepted() int { return p.results["IN"] + p.results["WROTE"] }

// probesSince are the prober's lines since from, by way and password.
func (r *shutRun) probesSince(t *testing.T, from time.Time) map[string]*probed {
	t.Helper()
	seen := map[string]*probed{}
	for _, line := range strings.Split(r.kubectl(t, "", "logs", "prober"), "\n") {
		fields := strings.Fields(line)
		if len(fields) != 4 {
			continue
		}
		at, err := strconv.ParseInt(fields[0], 10, 64)
		if err != nil || at < from.Unix() {
			continue
		}
		key := fields[1] + "/" + fields[2]
		if seen[key] == nil {
			seen[key] = &probed{results: map[string]int{}, first: -1}
		}
		seen[key].add(fields[3], at-from.Unix())
	}
	return seen
}

func (p *probed) add(result string, after int64) {
	p.results[result]++
	if result != "IN" && result != "WROTE" {
		return
	}
	if p.first < 0 {
		p.first = after
	}
	p.last = after
}

// requireNoOldLogin checks that no Service accepted, since from, a password that is not the filed one, and
// reports per way in and password what was accepted and when. The pod's own address is only recorded.
func (r *shutRun) requireNoOldLogin(t *testing.T, name string, from time.Time) {
	t.Helper()
	seen := r.probesSince(t, from)
	keys := make([]string, 0, len(seen))
	for key := range seen {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		got := seen[key]
		t.Logf("%s probe %-16s %v accepted from +%ds to +%ds", name, key, got.results, got.first, got.last)
		if got.accepted() > 0 && !strings.HasSuffix(key, "/current") && !strings.HasPrefix(key, "podaddr/") {
			t.Errorf("%s: %s was accepted %d times", name, key, got.accepted())
		}
	}
	if len(keys) != 9 {
		t.Errorf("%s: the prober reported %d ways, want 9", name, len(keys))
	}
}

// requireShut watches, for a while, that no Service lets anyone in.
func (r *shutRun) requireShut(t *testing.T, name string) {
	t.Helper()
	from := time.Now().Add(time.Second)
	time.Sleep(45 * time.Second)
	for _, line := range strings.Split(r.kubectl(t, "", "logs", "prober", "--since=40s"), "\n") {
		fields := strings.Fields(line)
		if len(fields) == 4 && fields[1] != "podaddr" && fields[3] != "SHUT" {
			t.Fatalf("%s: the database is not shut: %s", name, line)
		}
	}
	t.Logf("%s: shut since %s; endpoints:\n%s", name, from.Format(time.TimeOnly), r.kubectl(t, "", "get", "endpointslices", "--no-headers"))
}

func (r *shutRun) row(t *testing.T) *domain.DatabaseInstance {
	t.Helper()
	row, err := r.projects.instances.FindByProjectID(r.lab.project)
	if err != nil {
		t.Fatal(err)
	}
	return row
}

func (r *shutRun) request() domain.RestoreRequest {
	return domain.RestoreRequest{TargetTime: &domain.ZonedTime{Time: r.point}}
}

// restore runs the whole in-place restore and checks what it leaves behind.
func (r *shutRun) restore(ctx context.Context, t *testing.T, name string, req domain.RestoreRequest, wantErr bool) {
	t.Helper()
	from := time.Now()
	err := r.restorer.Restore(ctx, r.lab.adapter, r.lab.project, req)
	t.Logf("%s: restore took %s, error %v", name, time.Since(from).Round(time.Second), err)
	if (err != nil) != wantErr {
		t.Fatalf("%s: %v", name, err)
	}
	if row := r.row(t); row.Status != string(domain.StatusActive) {
		t.Fatalf("%s: project %s %s %q", name, row.Status, row.CurrentStep, row.FailureReason)
	}
	time.Sleep(8 * time.Second)
	r.requireNoOldLogin(t, name, from)
	// One copy has no replica behind its replica Service.
	ways := []string{"primary", "replica"}[:min(r.lab.plan.Instances, 2)]
	for _, way := range ways {
		out := r.kubectl(t, "", "logs", "prober", "--since=5s")
		if !strings.Contains(out, way+" current WROTE") && !strings.Contains(out, way+" current IN") {
			t.Errorf("%s: the current password is not accepted on the %s Service afterwards", name, way)
		}
	}
}

// stoppingStreamer ends the run's context in the middle of the replay: a lock on a table the replay writes to, after
// it has replayed the password change, holds it there until the run is stopped.
type stoppingStreamer struct {
	client *k8s.Client
	stop   func()
}

func (s stoppingStreamer) StreamExecInPod(ctx context.Context, namespace, pod, container string, cmd []string, stdin io.Reader, stdout io.Writer) error {
	if cmd[0] != "bash" {
		return s.client.StreamExecInPod(ctx, namespace, pod, container, cmd, stdin, stdout)
	}
	query := func(statement string) (string, error) {
		return s.client.ExecInPod(context.WithoutCancel(ctx), namespace, pod, container, []string{"mysql",
			"--defaults-extra-file=" + provisioner.MOCOAdminDefaultsFile, "--batch", "--skip-column-names", "-e", statement})
	}
	go func() { _, _ = query("LOCK TABLES app.notes READ; SELECT SLEEP(20)") }()
	if err := awaitSession(ctx, query, "User sleep"); err != nil {
		return fmt.Errorf("the lock was not taken: %w", err)
	}
	go func() {
		if awaitSession(ctx, query, "Waiting for table metadata lock") == nil {
			s.stop()
		}
	}()
	return s.client.StreamExecInPod(ctx, namespace, pod, container, cmd, stdin, stdout)
}

// awaitSession waits until a session of the server is in state.
func awaitSession(ctx context.Context, query func(string) (string, error), state string) error {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	for {
		out, err := query("SELECT COUNT(*) FROM information_schema.PROCESSLIST WHERE STATE = '" + state + "'")
		if count := strings.TrimSpace(out); err == nil && count != "0" {
			return nil
		}
		select {
		case <-ctx.Done():
			return errors.Join(ctx.Err(), err)
		case <-time.After(200 * time.Millisecond):
		}
	}
}

// die replaces the database and stops, as a process that is killed does, when reached says so; the row is left
// as the recovery pass leaves it.
func (r *shutRun) die(ctx context.Context, t *testing.T, name string, reached func(ctx context.Context, stop func())) {
	t.Helper()
	target, err := r.lab.adapter.InPlaceRecoveryTarget(ctx, r.lab.inst, r.request())
	if err != nil {
		t.Fatalf("%s: target: %v", name, err)
	}
	run, stop := context.WithCancel(ctx)
	defer stop()
	from := time.Now()
	go reached(run, stop)
	err = r.lab.adapter.ReplaceDatabase(run, r.lab.inst, target)
	r.lab.adapter.SetPodStreamer(r.projects.lab.client)
	if err == nil || run.Err() == nil {
		t.Fatalf("%s: the run was not stopped part way: %v", name, err)
	}
	t.Logf("%s: stopped after %s: %v", name, time.Since(from).Round(time.Second), err)
	row := r.row(t)
	row.Status, row.CurrentStep = string(domain.StatusRestoring), domain.RestoreStepRestoreStopped
	row.FailureReason = InPlaceInterruptedReason
	if err := r.projects.instances.Update(row); err != nil {
		t.Fatal(err)
	}
	r.awaitRestoredTime(ctx, t)
	r.requireShut(t, name)
	r.requireNoOldLogin(t, name, from)
}

func (r *shutRun) awaitRestoredTime(ctx context.Context, t *testing.T) {
	t.Helper()
	err := r.lab.adapter.poller.WaitUntilReady(ctx, "restored", func(ctx context.Context) (bool, error) {
		cluster, err := r.lab.client.GetCRD(ctx, k8s.MOCOClusterGVR, r.lab.namespace, k8s.MySQLClusterName(r.lab.inst.Infra))
		return err == nil && k8s.MySQLClusterRestored(cluster), nil
	})
	if err != nil {
		t.Fatalf("the restore was never loaded: %v", err)
	}
}

// whenCluster stops the run once the cluster the run creates is as is says.
func (r *shutRun) whenCluster(t *testing.T, is func(restoring, restored bool) bool) func(context.Context, func()) {
	t.Helper()
	// The cluster there may itself be an earlier restore's.
	replaced, err := r.lab.client.GetCRD(context.Background(), k8s.MOCOClusterGVR, r.lab.namespace, k8s.MySQLClusterName(r.lab.inst.Infra))
	if err != nil {
		t.Fatal(err)
	}
	return func(ctx context.Context, stop func()) {
		for ctx.Err() == nil {
			cluster, err := r.lab.client.GetCRD(ctx, k8s.MOCOClusterGVR, r.lab.namespace, k8s.MySQLClusterName(r.lab.inst.Infra))
			if err == nil && cluster.GetUID() != replaced.GetUID() {
				_, restoring := cluster.Object["spec"].(map[string]interface{})["restore"]
				if is(restoring, restoring && k8s.MySQLClusterRestored(cluster)) {
					stop()
					return
				}
			}
			time.Sleep(200 * time.Millisecond)
		}
	}
}

func newShutRun(ctx context.Context, t *testing.T, client *k8s.Client, kubeconfig string, instances int) *shutRun {
	t.Helper()
	lab := newMOCOLab(t, client, instances)
	lab.sql(ctx, t, lab.namespace, lab.project,
		"CREATE TABLE app.notes (id INT AUTO_INCREMENT PRIMARY KEY, body TEXT)", insertMOCONotes(100),
		"CREATE TABLE app.probe (id INT AUTO_INCREMENT PRIMARY KEY, who VARCHAR(64), at TIMESTAMP DEFAULT CURRENT_TIMESTAMP)",
		"CREATE USER 'cust'@'%' IDENTIFIED BY '"+shutOld+"'", "GRANT ALL ON app.* TO 'cust'@'%'")
	lab.requireHealthy(ctx, t)
	lab.backup(ctx, t)
	lab.sql(ctx, t, lab.namespace, lab.project, "ALTER USER 'cust'@'%' IDENTIFIED BY '"+shutMid+"'", insertMOCONotes(50))
	// A time is restored only once it is well after the backup.
	time.Sleep(storeClockSlack + 2*time.Second)
	point := time.Now().UTC().Truncate(time.Second)
	time.Sleep(1100 * time.Millisecond)
	// The current password, set after the point: no copy of the database holds it at the point.
	lab.sql(ctx, t, lab.namespace, lab.project, "ALTER USER 'cust'@'%' IDENTIFIED BY '"+shutCurrent+"'", insertMOCONotes(25))
	time.Sleep(1100 * time.Millisecond)
	if err := lab.adapter.ShipBinlogs(ctx, lab.inst); err != nil {
		t.Fatalf("ShipBinlogs: %v", err)
	}
	instancesStore, err := storage.NewFileSystemStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	lab.inst.StorageSize = lab.plan.StorageSize
	if err := instancesStore.Create(lab.inst); err != nil {
		t.Fatal(err)
	}
	projects := &shutProjects{lab: lab, instances: instancesStore}
	r := &shutRun{lab: lab, projects: projects, point: point, kube: kubeconfig,
		restorer: NewInPlaceRestore(InPlaceRestoreConfig{Projects: projects, Instances: instancesStore, Probe: projects})}
	r.startProber(t)
	return r
}

func (r *shutRun) rows(ctx context.Context, t *testing.T) string {
	t.Helper()
	return r.lab.sql(ctx, t, r.lab.namespace, r.lab.project, "SELECT COUNT(*) FROM app.notes")
}

func TestMOCORestoreInPlaceStaysShutUntilItsLoginsMatch(t *testing.T) {
	kubeconfig := os.Getenv("MOCO_IT_KUBECONFIG")
	if kubeconfig == "" {
		t.Skip("MOCO_IT_KUBECONFIG is not set")
	}
	instances, _ := strconv.Atoi(os.Getenv("MOCO_IT_INSTANCES"))
	instances = max(instances, 1)
	scenarios := os.Getenv("MOCO_IT_SCENARIOS")
	if scenarios == "" {
		scenarios = "point,latest,way-back,died-created,died-restored,died-replaying"
	}
	ctx, cancel := context.WithTimeout(context.Background(), 75*time.Minute)
	defer cancel()
	raw, err := k8s.NewClientWith(k8s.ClientOptions{KubeconfigPath: kubeconfig})
	if err != nil {
		t.Fatal(err)
	}
	client := raw.WithProjectAccess(k8s.ProjectAccess{ClusterRole: "cluster-admin", ServiceAccount: "default", Namespace: "default"})
	r := newShutRun(ctx, t, client, kubeconfig, instances)

	for _, scenario := range strings.Split(scenarios, ",") {
		switch scenario {
		case "point":
			r.restore(ctx, t, scenario, r.request(), false)
			if got := r.rows(ctx, t); got != "150" {
				t.Errorf("point in time: %s rows, want 150", got)
			}
		case "latest":
			r.restore(ctx, t, scenario, domain.RestoreRequest{}, false)
		case "way-back":
			r.lab.sql(ctx, t, r.lab.namespace, r.lab.project, insertMOCONotes(7))
			before := r.rows(ctx, t)
			r.projects.failOnce = errors.New("the logins could not be set")
			r.restore(ctx, t, scenario, r.request(), true)
			if got := r.rows(ctx, t); got != before {
				t.Errorf("after the way back: %s rows, want %s", got, before)
			}
		case "died-created":
			r.die(ctx, t, scenario, r.whenCluster(t, func(restoring, _ bool) bool { return restoring }))
			r.restore(ctx, t, scenario+", next restore", r.request(), false)
		case "died-restored":
			r.die(ctx, t, scenario, r.whenCluster(t, func(_, restored bool) bool { return restored }))
			r.restore(ctx, t, scenario+", next restore", r.request(), false)
		case "died-replaying":
			r.die(ctx, t, scenario, func(_ context.Context, stop func()) {
				r.lab.adapter.SetPodStreamer(stoppingStreamer{client: r.lab.client, stop: stop})
			})
			r.restore(ctx, t, scenario+", next restore", r.request(), false)
		default:
			t.Fatalf("unknown scenario %q", scenario)
		}
	}
}
