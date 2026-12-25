package service

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
	"github.com/excalibase/provisioning-poc/internal/testutil/proxyexec"
)

// EXC-1170: a Postgres project used only over direct connections makes no
// platform call, so the sweep reads its clients' work from the database.

type postgresIdleFixture struct {
	*idleFixture
	kube     *k8s.MockClient
	svc      *ProvisioningService
	counters *fakeWorkCounters
}

func newPostgresIdleFixture(t *testing.T) *postgresIdleFixture {
	t.Helper()
	f := &postgresIdleFixture{
		idleFixture: newIdleFixture(t),
		kube:        k8s.NewMockClient(),
		counters:    &fakeWorkCounters{counts: map[string]int64{}},
	}
	f.svc = NewProvisioningService(f.instances, provisioner.NewFactory(), f.kube)
	f.svc.WireIdleActivity(f.scheduler, f.counters)
	return f
}

// postgresProject is a Free project on its own cluster; its pods answer
// readings from kube.ExecOutput.
func (f *postgresIdleFixture) postgresProject(t *testing.T, id string, age time.Duration, change ...func(*domain.DatabaseInstance, *unstructured.Unstructured)) {
	t.Helper()
	f.project(t, id, domain.Free, age)
	inst, _ := f.instances.FindByProjectID(id)
	inst.DBType, inst.DeploymentMode = domain.PostgreSQL, domain.ModeK8s
	inst.Namespace, inst.Infra = "ns-"+id, domain.NewInfraNames(id)
	cluster := &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": "postgresql.cnpg.io/v1", "kind": "Cluster",
		"metadata": map[string]interface{}{"name": inst.Infra.PostgresCluster(), "namespace": inst.Namespace},
		"status": map[string]interface{}{
			"currentPrimary": inst.Infra.PostgresPod(1),
			"instanceNames":  []interface{}{inst.Infra.PostgresPod(1)},
		},
	}}
	for _, apply := range change {
		apply(inst, cluster)
	}
	if err := f.instances.Update(inst); err != nil {
		t.Fatal(err)
	}
	if err := f.kube.ApplyCRD(context.Background(), k8s.CNPGClusterGVR, inst.Namespace, cluster); err != nil {
		t.Fatal(err)
	}
}

// reads sets what an instance answers: statements counted, when the counts
// were last reset, and client statements running now.
func (f *postgresIdleFixture) reads(id string, instance int, answer string) {
	pod := domain.NewInfraNames(id).PostgresPod(instance)
	if f.kube.ExecOutput == nil {
		f.kube.ExecOutput = map[string]string{}
	}
	f.kube.ExecOutput["ns-"+id+"/"+pod] = answer + "\n"
}

func (f *postgresIdleFixture) execs() int { return len(f.kube.ExecStdin) }

// The bug: clients worked on the database every day and nothing called the
// platform for a month.
func TestIdlePause_DirectPostgresClientWorkKeepsTheProject(t *testing.T) {
	f := newPostgresIdleFixture(t)
	f.postgresProject(t, "pg1", 30*day)
	f.reads("pg1", 1, "10|100|0")
	if report := f.run(t); len(report.Paused)+len(report.Warned) != 0 {
		t.Fatalf("a project in use was treated as idle: %+v", report)
	}
	for week := 1; week <= 3; week++ {
		f.clock.Advance(7*day + time.Hour)
		f.reads("pg1", 1, strings.Repeat("1", week+2)+"|100|0")
		if report := f.run(t); len(report.Paused)+len(report.Warned) != 0 {
			t.Fatalf("week %d: a project in use was treated as idle: %+v", week, report)
		}
	}
	row, ok, _ := f.activity.GetProjectActivity(context.Background(), "pg1")
	if !ok || row.LastSeenSource != string(domain.ActivitySourceDatabase) {
		t.Errorf("activity row %+v (seen %v)", row, ok)
	}
}

// A project nobody uses is warned at six days and paused at seven.
func TestIdlePause_UnusedPostgresProjectIsWarnedAndPaused(t *testing.T) {
	f := newPostgresIdleFixture(t)
	f.postgresProject(t, "pg1", time.Hour)
	f.reads("pg1", 1, "0|100|0")
	f.run(t) // the first reading, the baseline
	f.clock.Advance(6*day + time.Hour)
	if report := f.run(t); len(report.Warned) != 1 || len(report.Paused) != 0 {
		t.Fatalf("day six: %+v", report)
	}
	f.clock.Advance(day)
	if report := f.run(t); len(report.Paused) != 1 || f.pauser.reasons[0] != domain.PauseReasonIdle {
		t.Fatalf("day seven: %+v", report)
	}
}

// Only a project the sweep would warn or pause is read, once there is a
// reading to compare with.
func TestIdlePause_PostgresIsReadOnlyWhenDue(t *testing.T) {
	f := newPostgresIdleFixture(t)
	f.postgresProject(t, "pg1", time.Hour)
	f.reads("pg1", 1, "0|100|0")
	f.run(t)
	if f.execs() != 1 {
		t.Fatalf("no baseline was taken: %d reads", f.execs())
	}
	for hour := 0; hour < 5*24; hour += 12 {
		f.clock.Advance(12 * time.Hour)
		f.run(t)
	}
	if f.execs() != 1 {
		t.Fatalf("a project not yet due was read: %d reads", f.execs())
	}
	f.clock.Advance(day)
	f.run(t)
	if f.execs() != 2 {
		t.Fatalf("a due project was not read: %d reads", f.execs())
	}
}

// Counts that were reset or went back are activity once, never idleness and
// never for ever.
func TestIdlePause_PostgresResetIsActivityOnce(t *testing.T) {
	for name, after := range map[string]string{
		"counts reset":     "10|200|0",
		"counts went back": "3|100|0",
	} {
		t.Run(name, func(t *testing.T) {
			f := newPostgresIdleFixture(t)
			f.postgresProject(t, "pg1", 30*day)
			f.reads("pg1", 1, "10|100|0")
			f.run(t)
			f.reads("pg1", 1, after)
			f.clock.Advance(7*day + time.Hour)
			if report := f.run(t); len(report.Paused)+len(report.Warned) != 0 {
				t.Fatalf("a reset read as idle: %+v", report)
			}
			f.clock.Advance(7*day + time.Hour)
			if report := f.run(t); len(report.Paused) != 1 {
				t.Fatalf("one reset kept it for ever: %+v", report)
			}
		})
	}
}

// A client statement still running is use, though it is not counted yet.
func TestIdlePause_RunningPostgresStatementIsActivity(t *testing.T) {
	f := newPostgresIdleFixture(t)
	f.postgresProject(t, "pg1", 30*day)
	f.reads("pg1", 1, "10|100|1")
	f.run(t)
	f.clock.Advance(7*day + time.Hour)
	if report := f.run(t); len(report.Paused)+len(report.Warned) != 0 {
		t.Fatalf("paused under a running statement: %+v", report)
	}
}

// Reads served by a standby are client work too.
func TestIdlePause_EveryPostgresInstanceIsRead(t *testing.T) {
	f := newPostgresIdleFixture(t)
	two := func(inst *domain.DatabaseInstance, cluster *unstructured.Unstructured) {
		_ = unstructured.SetNestedStringSlice(cluster.Object,
			[]string{inst.Infra.PostgresPod(1), inst.Infra.PostgresPod(2)}, "status", "instanceNames")
	}
	f.postgresProject(t, "pg1", 30*day, two)
	f.reads("pg1", 1, "10|100|0")
	f.reads("pg1", 2, "0|100|0")
	f.run(t)
	f.clock.Advance(7*day + time.Hour)
	f.reads("pg1", 2, "5|100|0")
	if report := f.run(t); len(report.Paused)+len(report.Warned) != 0 {
		t.Fatalf("work on the standby was missed: %+v", report)
	}
}

func TestIdlePause_UnreadablePostgresProjectIsLeftAlone(t *testing.T) {
	for name, setup := range map[string]func(*postgresIdleFixture){
		"exec fails": func(f *postgresIdleFixture) {
			f.kube.ExecError = map[string]error{"ns-pg1/" + domain.NewInfraNames("pg1").PostgresPod(1): errors.New("container not running")}
		},
		"not a reading": func(f *postgresIdleFixture) { f.reads("pg1", 1, "ERROR:  syntax error") },
		"not numbers":   func(f *postgresIdleFixture) { f.reads("pg1", 1, "a|b|c") },
		"no cluster": func(f *postgresIdleFixture) {
			_ = f.kube.DeleteCRD(context.Background(), k8s.CNPGClusterGVR, "ns-pg1", domain.NewInfraNames("pg1").PostgresCluster())
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newPostgresIdleFixture(t)
			f.postgresProject(t, "pg1", 30*day)
			f.reads("pg1", 1, "10|100|0")
			setup(f)
			if report := f.run(t); len(report.Paused)+len(report.Warned) != 0 || f.pauser.count() != 0 {
				t.Fatalf("paused without a reading: %+v", report)
			}
		})
	}
}

// A cluster that names no instance yet cannot be read.
func TestIdlePause_PostgresClusterWithoutInstancesIsLeftAlone(t *testing.T) {
	f := newPostgresIdleFixture(t)
	f.postgresProject(t, "pg1", 30*day, func(_ *domain.DatabaseInstance, cluster *unstructured.Unstructured) {
		delete(cluster.Object, "status")
	})
	if report := f.run(t); len(report.Paused)+len(report.Warned) != 0 {
		t.Fatalf("paused without a reading: %+v", report)
	}
}

// A sleeping database runs no Postgres: it is not asked, not woken and not in
// use. It is judged by what is already recorded, as before.
func TestIdlePause_SleepingPostgresIsNeitherReadNorInUse(t *testing.T) {
	asleep := map[string]func(*unstructured.Unstructured){
		"serverless sleep": func(c *unstructured.Unstructured) {
			c.SetLabels(map[string]string{k8s.ServerlessLabel: "true"})
			c.SetAnnotations(map[string]string{k8s.FencedInstancesAnnotation: `["*"]`})
		},
		"hibernated": func(c *unstructured.Unstructured) { c.SetAnnotations(map[string]string{"cnpg.io/hibernation": "on"}) },
	}
	for name, sleep := range asleep {
		t.Run(name, func(t *testing.T) {
			f := newPostgresIdleFixture(t)
			f.postgresProject(t, "pg1", 30*day, func(_ *domain.DatabaseInstance, c *unstructured.Unstructured) { sleep(c) })
			report := f.run(t)
			if f.execs() != 0 || len(report.Paused) != 1 {
				t.Fatalf("%d reads, report %+v", f.execs(), report)
			}
		})
	}
}

// A read replica and a project without a database behave as before.
func TestIdlePause_ReplicaAndNoDatabaseAreNotRead(t *testing.T) {
	f := newPostgresIdleFixture(t)
	f.postgresProject(t, "rep", 30*day, func(inst *domain.DatabaseInstance, _ *unstructured.Unstructured) {
		inst.Kind, inst.SourceProjectID = domain.KindReadReplica, "src"
	})
	created := f.clock.Now().Add(-30 * day)
	if err := f.instances.Create(&domain.DatabaseInstance{
		ProjectID: "nodb", OrgID: "o", Tier: domain.Free, Status: "ACTIVE", DeploymentMode: domain.ModeK8s,
		DBType: domain.PostgreSQL, NoDatabase: true, CreatedAt: &domain.FlexTime{Time: created},
	}); err != nil {
		t.Fatal(err)
	}
	report := f.run(t)
	if f.execs() != 0 || len(report.Paused) != 1 || report.Paused[0] != "rep" {
		t.Fatalf("%d reads, report %+v", f.execs(), report)
	}
}

// The reading leaves out every login the platform itself uses, and on a
// DocumentDB project the gateway's and the extension's own.
func TestIdlePause_PostgresReadingLeavesThePlatformOut(t *testing.T) {
	platform := []string{"postgres", "streaming_replica", "cnpg_metrics_exporter", "cnpg_pooler_pgbouncer",
		"cdc_watcher", "excalibase_scheduler", "auth_admin"}
	documentDBOnly := []string{"documentdb", "documentdb_bg_worker_role"}
	clients := []string{"excalibase_app", "excalibase_runtime", "excalibase_reader"}
	for _, documentDB := range []bool{false, true} {
		script := readingScript(t, documentDB)
		assertExcluded(t, script, platform, true)
		assertExcluded(t, script, documentDBOnly, documentDB)
		assertExcluded(t, script, clients, false)
	}
}

// readingScript is what the sweep sends a due project's database.
func readingScript(t *testing.T, documentDB bool) string {
	t.Helper()
	f := newPostgresIdleFixture(t)
	f.postgresProject(t, "pg1", 30*day, func(inst *domain.DatabaseInstance, _ *unstructured.Unstructured) {
		inst.DocumentDB = documentDB
	})
	f.reads("pg1", 1, "1|100|0")
	f.run(t)
	if f.execs() != 1 {
		t.Fatalf("%d reads", f.execs())
	}
	return f.kube.ExecStdin[0]
}

func assertExcluded(t *testing.T, script string, roles []string, want bool) {
	t.Helper()
	for _, role := range roles {
		if strings.Contains(script, "'"+role+"'") != want {
			t.Errorf("%s excluded = %v, want %v", role, !want, want)
		}
	}
}

// A single host's Postgres is read inside its own container.
func TestIdlePause_SingleHostPostgresIsReadInItsContainer(t *testing.T) {
	f := newPostgresIdleFixture(t)
	engine := &answeringDocker{answer: "10|100|0\n"}
	f.svc.SetDockerClient(engine)
	f.project(t, "pg1", domain.Free, 30*day)
	inst, _ := f.instances.FindByProjectID("pg1")
	inst.DBType, inst.Namespace = domain.PostgreSQL, "container-1"
	_ = f.instances.Update(inst)
	f.run(t)
	f.clock.Advance(7*day + time.Hour)
	engine.answer = "11|100|0\n"
	if report := f.run(t); len(report.Paused)+len(report.Warned) != 0 || engine.container != "container-1" {
		t.Fatalf("report %+v read %q", report, engine.container)
	}
	engine.err = errors.New("no such container")
	f.clock.Advance(7*day + time.Hour)
	if report := f.run(t); len(report.Paused)+len(report.Warned) != 0 {
		t.Fatalf("paused without a reading: %+v", report)
	}
}

type answeringDocker struct {
	provisioner.DockerClient
	answer    string
	err       error
	container string
}

func (d *answeringDocker) ExecInContainerStdin(_ context.Context, container string, cmd []string, _ string) (string, error) {
	proxyexec.Check(cmd)
	d.container = container
	return d.answer, d.err
}
