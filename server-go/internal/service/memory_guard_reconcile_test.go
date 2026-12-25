package service

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
	"github.com/excalibase/provisioning-poc/internal/testutil/proxyexec"
)

// seedOlderCluster stores a cluster of the given memory as it was made before
// the memory guard (bug 56): none of its settings, and the tenant's own.
func (h *rotationHarness) seedOlderCluster(memory string, tenant map[string]string) {
	cluster := k8s.BuildPostgreSQLCluster(k8s.PostgreSQLClusterOpts{ProjectID: rotProject, Infra: domain.NewInfraNames(rotProject), Namespace: rotNamespace,
		Tier: config.TierConfig{Instances: 1, StorageSize: "5Gi", Memory: memory, CPU: "0.5"}, Parameters: tenant})
	for _, name := range []string{"max_parallel_workers_per_gather", "hash_mem_multiplier"} {
		unstructured.RemoveNestedField(cluster.Object, "spec", "postgresql", "parameters", name)
	}
	if _, chose := tenant["work_mem"]; !chose {
		unstructured.RemoveNestedField(cluster.Object, "spec", "postgresql", "parameters", "work_mem")
	}
	if _, chose := tenant["jit"]; !chose {
		unstructured.RemoveNestedField(cluster.Object, "spec", "postgresql", "parameters", "jit")
	}
	cluster.SetAnnotations(nil)
	h.kube.CRDs[rotNamespace+"/"+rotProject+"-postgres"] = cluster
}

func (h *rotationHarness) clusterSetting(name string) (string, bool) {
	cluster := h.kube.CRDs[rotNamespace+"/"+rotProject+"-postgres"]
	value, found, _ := unstructured.NestedString(cluster.Object, "spec", "postgresql", "parameters", name)
	return value, found
}

func (h *rotationHarness) clusterWrites() (n int) {
	for _, call := range h.kube.Calls {
		if call == "UpdateCRD:"+rotNamespace+"/clusters" {
			n++
		}
	}
	return n
}

// Bug 56: a Free database made before the guard gets it on the next pass, as a
// reload (a plain spec change), never a restart of the platform's making.
func TestReconcileMemoryGuards_GivesAnOlderFreeClusterTheGuard(t *testing.T) {
	h := newRotationHarness(t)
	h.seedOlderCluster("512Mi", map[string]string{"work_mem": "8MB"})

	report := h.svc.ReconcileMemoryGuards(context.Background())
	if len(report.Failed) != 0 || report.Updated != 1 {
		t.Fatalf("report = %+v", report)
	}
	for name, want := range map[string]string{"max_parallel_workers_per_gather": "0", "jit": "off", "hash_mem_multiplier": "1", "work_mem": "8MB"} {
		if got, _ := h.clusterSetting(name); got != want {
			t.Errorf("%s = %q, want %q", name, got, want)
		}
	}
}

// The customer's own jit=on is theirs: the pass never overwrites it.
func TestReconcileMemoryGuards_KeepsTheTenantsOwnJIT(t *testing.T) {
	h := newRotationHarness(t)
	h.seedOlderCluster("512Mi", map[string]string{"jit": "on"})

	h.svc.ReconcileMemoryGuards(context.Background())
	if got, _ := h.clusterSetting("jit"); got != "on" {
		t.Errorf("jit = %q, want the tenant's on", got)
	}
	if got, _ := h.clusterSetting("max_parallel_workers_per_gather"); got != "0" {
		t.Errorf("max_parallel_workers_per_gather = %q, want 0", got)
	}
}

// Control: a plan of 2Gi or more is not touched, and a cluster already at its
// settings is not written again.
func TestReconcileMemoryGuards_LeavesLargeAndGuardedClustersAlone(t *testing.T) {
	h := newRotationHarness(t)
	h.seedOlderCluster("4Gi", nil)
	h.kube.Calls = nil
	if report := h.svc.ReconcileMemoryGuards(context.Background()); report.Updated != 0 || h.clusterWrites() != 0 {
		t.Fatalf("a 4Gi cluster was changed: %+v, writes %d", report, h.clusterWrites())
	}

	h.seedOlderCluster("512Mi", nil)
	h.svc.ReconcileMemoryGuards(context.Background())
	h.kube.Calls = nil
	if report := h.svc.ReconcileMemoryGuards(context.Background()); report.Updated != 0 || h.clusterWrites() != 0 {
		t.Fatalf("a guarded cluster was written again: %+v, writes %d", report, h.clusterWrites())
	}
}

// guardDocker answers the pg_settings read from a table and records each
// ALTER SYSTEM; a setting it was given is "from the configuration file", one it
// sets itself comes from postgresql.auto.conf, as in Postgres.
type guardDocker struct {
	provisioner.DockerClient
	current map[string]map[string]string
	fromAlt map[string]map[string]bool
	sent    []string
	err     error
}

// ExecInContainerStdin answers, and a script that ran prints its end marker.
func (d *guardDocker) ExecInContainerStdin(ctx context.Context, id string, cmd []string, stdin string) (string, error) {
	out, err := d.answer(ctx, id, cmd, stdin)
	return ranToTheEnd(stdin, out, err)
}

func (d *guardDocker) answer(_ context.Context, id string, cmd []string, stdin string) (string, error) {
	proxyexec.Check(cmd)
	if d.err != nil {
		return "", d.err
	}
	d.sent = append(d.sent, id+": "+stdin)
	if strings.Contains(stdin, "pg_settings") {
		var out strings.Builder
		for name, value := range d.current[id] {
			file := ""
			if d.fromAlt[id][name] {
				file = "/var/lib/postgresql/data/postgresql.auto.conf"
			}
			out.WriteString(name + "=" + value + "=" + file + "\n")
		}
		return out.String(), nil
	}
	for _, line := range strings.Split(stdin, "\n") {
		if rest, ok := strings.CutPrefix(line, "ALTER SYSTEM SET "); ok {
			name, value, _ := strings.Cut(strings.TrimSuffix(rest, ";"), " = ")
			d.current[id][name] = strings.Trim(value, "'")
			if d.fromAlt[id] == nil {
				d.fromAlt[id] = map[string]bool{}
			}
			d.fromAlt[id][name] = true
		}
		if rest, ok := strings.CutPrefix(line, "ALTER SYSTEM RESET "); ok {
			delete(d.current[id], strings.TrimSuffix(rest, ";"))
			delete(d.fromAlt[id], strings.TrimSuffix(rest, ";"))
		}
	}
	return "", nil
}

func (d *guardDocker) alters() (n int) {
	for _, sent := range d.sent {
		n += strings.Count(sent, "ALTER SYSTEM")
	}
	return n
}

func hostGuardProject(id string, tier domain.TierType, status string) *domain.DatabaseInstance {
	return &domain.DatabaseInstance{ProjectID: id, OrgID: "org", Namespace: "ctr-" + id, DBType: domain.PostgreSQL,
		DeploymentMode: domain.ModeDocker, Tier: tier, Status: status}
}

// On a single host the pass sets the running container's settings and reloads:
// no restart, and a second pass has nothing to do.
func TestReconcileMemoryGuards_SingleHostGuardsARunningFreeContainer(t *testing.T) {
	docker := &guardDocker{fromAlt: map[string]map[string]bool{}, current: map[string]map[string]string{"ctr-free": {
		"max_parallel_workers_per_gather": "2", "jit": "on", "hash_mem_multiplier": "2"}}}
	svc := hostArchiveSvc(t, features.NewStatic(), &archiveDocker{}, hostGuardProject("free", domain.Free, "ACTIVE"))
	svc.SetDockerClient(docker)

	report := svc.ReconcileMemoryGuards(context.Background())
	if len(report.Failed) != 0 || report.Updated != 1 {
		t.Fatalf("report = %+v", report)
	}
	for name, want := range map[string]string{"max_parallel_workers_per_gather": "0", "jit": "off", "hash_mem_multiplier": "1"} {
		if got := docker.current["ctr-free"][name]; got != want {
			t.Errorf("%s = %q, want %q", name, got, want)
		}
	}
	if !strings.Contains(strings.Join(docker.sent, "\n"), "pg_reload_conf()") {
		t.Error("the new settings were not reloaded")
	}
	before := docker.alters()
	if again := svc.ReconcileMemoryGuards(context.Background()); again.Updated != 0 || docker.alters() != before {
		t.Fatalf("second pass: %+v, alters %d -> %d", again, before, docker.alters())
	}
}

func TestReconcileMemoryGuards_SingleHostLeavesLargePausedAndMySQLAlone(t *testing.T) {
	mysql := hostGuardProject("my", domain.Free, "ACTIVE")
	mysql.DBType = domain.MySQL
	for name, project := range map[string]*domain.DatabaseInstance{
		"standard": hostGuardProject("std", domain.Standard, "ACTIVE"),
		"paused":   hostGuardProject("pa", domain.Free, string(domain.StatusPaused)),
		"mysql":    mysql,
	} {
		docker := &guardDocker{fromAlt: map[string]map[string]bool{}, current: map[string]map[string]string{"ctr-" + project.ProjectID: {}}}
		svc := hostArchiveSvc(t, features.NewStatic(), &archiveDocker{}, project)
		svc.SetDockerClient(docker)
		if report := svc.ReconcileMemoryGuards(context.Background()); report.Updated != 0 || docker.alters() != 0 {
			t.Errorf("%s: report %+v, alters %d", name, report, docker.alters())
		}
	}
}

func TestReconcileMemoryGuards_SingleHostReportsAContainerItCannotReach(t *testing.T) {
	docker := &guardDocker{err: errors.New("no such container")}
	svc := hostArchiveSvc(t, features.NewStatic(), &archiveDocker{}, hostGuardProject("free", domain.Free, "ACTIVE"))
	svc.SetDockerClient(docker)
	if report := svc.ReconcileMemoryGuards(context.Background()); len(report.Failed) != 1 || report.Updated != 0 {
		t.Fatalf("report = %+v", report)
	}
}

// A container that grew to a larger plan gets Postgres's own back, but only for
// a setting the platform wrote: one given on the command line is left.
func TestReconcileMemoryGuards_SingleHostGivesALargerPlanItsDefaultsBack(t *testing.T) {
	docker := &guardDocker{
		fromAlt: map[string]map[string]bool{"ctr-std": {"max_parallel_workers_per_gather": true, "jit": true}},
		current: map[string]map[string]string{"ctr-std": {"max_parallel_workers_per_gather": "0", "jit": "off", "hash_mem_multiplier": "1"}},
	}
	svc := hostArchiveSvc(t, features.NewStatic(), &archiveDocker{}, hostGuardProject("std", domain.Standard, "ACTIVE"))
	svc.SetDockerClient(docker)

	if report := svc.ReconcileMemoryGuards(context.Background()); report.Updated != 1 || len(report.Failed) != 0 {
		t.Fatalf("report = %+v", report)
	}
	if _, set := docker.current["ctr-std"]["max_parallel_workers_per_gather"]; set {
		t.Error("the platform's own setting stayed on a 4Gi container")
	}
	if got := docker.current["ctr-std"]["hash_mem_multiplier"]; got != "1" {
		t.Errorf("hash_mem_multiplier = %q: a setting the platform did not write was reset", got)
	}
}

// seedOlderClusters stores count Free projects whose clusters run the
// platform's earlier work_mem.
func (h *rotationHarness) seedOlderClusters(t *testing.T, count int) (names []string) {
	t.Helper()
	for i := range count {
		id := fmt.Sprintf("paced-%02d", i)
		infra := domain.NewInfraNames(id)
		if err := h.store.Create(&domain.DatabaseInstance{ProjectID: id, OrgID: "org1", Namespace: "ns-" + id, Infra: infra,
			DBType: domain.PostgreSQL, Tier: domain.Free, Status: "ACTIVE"}); err != nil {
			t.Fatalf("seed project: %v", err)
		}
		cluster := k8s.BuildPostgreSQLCluster(k8s.PostgreSQLClusterOpts{ProjectID: id, Infra: infra, Namespace: "ns-" + id,
			Tier: config.TierConfig{Instances: 1, StorageSize: "5Gi", Memory: "512Mi", CPU: "0.5"}})
		if err := unstructured.SetNestedField(cluster.Object, "2MB", "spec", "postgresql", "parameters", "work_mem"); err != nil {
			t.Fatal(err)
		}
		name := "ns-" + id + "/" + infra.PostgresCluster()
		h.kube.CRDs[name] = cluster
		names = append(names, name)
	}
	return names
}

func (h *rotationHarness) onWorkMem(names []string, value string) (n int) {
	for _, name := range names {
		if got, _, _ := unstructured.NestedString(h.kube.CRDs[name].Object, "spec", "postgresql", "parameters", "work_mem"); got == value {
			n++
		}
	}
	return n
}

// A changed default reaches the databases that already run a few per pass, never
// all of them at once, and all of them in the end.
func TestReconcileMemoryGuards_MovesAFewDatabasesPerPass(t *testing.T) {
	h := newRotationHarness(t)
	names := h.seedOlderClusters(t, 12)

	total := 0
	for pass, want := range []int{5, 5, 2, 0} {
		report := h.svc.ReconcileMemoryGuards(context.Background())
		total += want
		if report.Updated != want || len(report.Failed) != 0 || h.onWorkMem(names, "1MB") != total {
			t.Fatalf("pass %d: report = %+v, on 1MB %d, want %d updated", pass+1, report, h.onWorkMem(names, "1MB"), want)
		}
	}
}

// A database that cannot be read takes no place of the few, so it never holds
// the others back.
func TestReconcileMemoryGuards_AFailingDatabaseDoesNotHoldTheOthersBack(t *testing.T) {
	h := newRotationHarness(t)
	names := h.seedOlderClusters(t, 12)
	for _, name := range names[:6] {
		delete(h.kube.CRDs, name)
	}

	// The store lists the projects in no fixed order, so only what was changed is
	// the same on every run, not how many failures a pass came across.
	for pass, want := range []int{5, 1, 0} {
		if report := h.svc.ReconcileMemoryGuards(context.Background()); report.Updated != want {
			t.Fatalf("pass %d: report = %+v, want %d updated", pass+1, report, want)
		}
	}
	if got := h.onWorkMem(names[6:], "1MB"); got != 6 {
		t.Errorf("%d of the 6 readable databases are on 1MB", got)
	}
}

func TestReconcileMemoryGuards_SingleHostMovesAFewContainersPerPass(t *testing.T) {
	docker := &guardDocker{fromAlt: map[string]map[string]bool{}, current: map[string]map[string]string{}}
	var projects []*domain.DatabaseInstance
	for i := range 7 {
		project := hostGuardProject(fmt.Sprintf("host-%d", i), domain.Free, "ACTIVE")
		docker.current[project.Namespace] = map[string]string{"work_mem": "2MB"}
		docker.fromAlt[project.Namespace] = map[string]bool{"work_mem": true}
		projects = append(projects, project)
	}
	svc := hostArchiveSvc(t, features.NewStatic(), &archiveDocker{}, projects...)
	svc.SetDockerClient(docker)

	for pass, want := range []int{5, 2, 0} {
		if report := svc.ReconcileMemoryGuards(context.Background()); report.Updated != want || len(report.Failed) != 0 {
			t.Fatalf("pass %d: report = %+v, want %d updated", pass+1, report, want)
		}
	}
}
