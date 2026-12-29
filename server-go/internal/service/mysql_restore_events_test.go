package service

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// EXC-1370: MOCO loads a dump, and replays its own logs, on a server that takes writes. A restored cluster
// therefore reads a copy of its settings with the event scheduler off, and the write that opens the database
// names the database's own settings again.

var restoredClusterKey = restoredNS + "/" + k8s.MySQLClusterName(domain.NewInfraNames(restoredProject))

// eventsSetting is event_scheduler in the settings the cluster names.
func eventsSetting(mock *k8s.MockClient, cluster *unstructured.Unstructured) string {
	config, there := mock.CRDs[cluster.GetNamespace()+"/"+k8s.MySQLClusterSettingsName(cluster)]
	if !there {
		return "missing"
	}
	value, _, _ := unstructured.NestedString(config.Object, "data", "event_scheduler")
	return value
}

func settingsNamed(lab *mysqlAdapterLab, key string) string {
	return k8s.MySQLClusterSettingsName(lab.mock.CRDs[key])
}

// clusterWrites keeps, for every write of a MySQL cluster, whether it was shut and what its settings said.
type clusterWrites struct {
	k8s.KubeClient
	mock *k8s.MockClient
	seen []string
}

func (k *clusterWrites) keep(gvr schema.GroupVersionResource, o *unstructured.Unstructured) {
	if gvr != k8s.MOCOClusterGVR {
		return
	}
	said := fmt.Sprintf("shut=%v events=%s", k8s.ShutForRestore(o), eventsSetting(k.mock, o))
	if len(k.seen) == 0 || k.seen[len(k.seen)-1] != said {
		k.seen = append(k.seen, said)
	}
}

func (k *clusterWrites) ApplyCRD(ctx context.Context, gvr schema.GroupVersionResource, ns string, o *unstructured.Unstructured) error {
	k.keep(gvr, o)
	return k.mock.ApplyCRD(ctx, gvr, ns, o)
}

func (k *clusterWrites) UpdateCRD(ctx context.Context, gvr schema.GroupVersionResource, ns string, o *unstructured.Unstructured) error {
	k.keep(gvr, o)
	return k.mock.UpdateCRD(ctx, gvr, ns, o)
}

func watchWrites(lab *mysqlAdapterLab) *clusterWrites {
	kube := &clusterWrites{KubeClient: lab.mock, mock: lab.mock}
	useKube(lab, kube)
	return kube
}

// useKube makes the adapter and its provisioner write through kube.
func useKube(lab *mysqlAdapterLab, kube k8s.KubeClient) {
	poll := provisioner.NewPoller(time.Millisecond, 100*time.Millisecond)
	lab.mysql = provisioner.NewMySQLProvisioner(kube)
	lab.mysql.SetPollers(poll, poll)
	lab.adapter.kube, lab.adapter.mysql = kube, lab.mysql
}

func replaceInPlace(lab *mysqlAdapterLab) error {
	return lab.adapter.ReplaceDatabase(context.Background(), lab.source, map[string]interface{}{"restorePoint": "2026-10-11T06:00:00Z"})
}

func replacedLab(t *testing.T) *mysqlAdapterLab {
	t.Helper()
	lab := newMySQLAdapterLab(t, sourceKeys()...)
	lab.liveSourceCluster(t)
	replaceAgain(t, lab)
	return lab
}

func replaceAgain(t *testing.T, lab *mysqlAdapterLab) {
	t.Helper()
	if err := replaceInPlace(lab); err != nil {
		t.Fatalf("ReplaceDatabase: %v", err)
	}
}

func admit(lab *mysqlAdapterLab) error {
	return lab.adapter.AdmitCustomers(context.Background(), lab.source)
}

// requireOwnSettings says the cluster reads the database's own settings again, which were never rewritten.
func requireOwnSettings(t *testing.T, lab *mysqlAdapterLab, clusterKey, own string) {
	t.Helper()
	if got := settingsNamed(lab, clusterKey); got != own {
		t.Errorf("the cluster reads %s, want its own %s", got, own)
	}
	if got := eventsSetting(lab.mock, lab.mock.CRDs[clusterKey]); got != "" {
		t.Errorf("event_scheduler is %q after the restore", got)
	}
}

func TestARebuiltDatabaseKeepsEventsOffUntilItIsAdmitted(t *testing.T) {
	lab := newMySQLAdapterLab(t, sourceKeys()...)
	lab.liveSourceCluster(t)
	own, before := settingsNamed(lab, sourceClusterKey), lab.mock.CRDs[sourceSettingsKey].DeepCopy()
	replaceAgain(t, lab)
	if got := eventsSetting(lab.mock, lab.mock.CRDs[sourceClusterKey]); got != "OFF" {
		t.Fatalf("the rebuilt cluster's event_scheduler setting is %q, want OFF", got)
	}
	lab.shut.statements = nil
	if err := admit(lab); err != nil {
		t.Fatalf("AdmitCustomers: %v", err)
	}
	requireOwnSettings(t, lab, sourceClusterKey, own)
	if !slices.Contains(lab.shut.statements, mysqlSchedulerSQL) {
		t.Errorf("admitted without seeing events on again: %q", lab.shut.statements)
	}
	if fmt.Sprint(lab.mock.CRDs[sourceSettingsKey].Object) != fmt.Sprint(before.Object) {
		t.Error("the database's own settings were rewritten")
	}
}

// One write opens and names the database's own settings: no order of two writes to get wrong.
func TestTheWriteThatOpensIsTheOneThatGivesEventsBack(t *testing.T) {
	lab := newMySQLAdapterLab(t, sourceKeys()...)
	lab.liveSourceCluster(t)
	writes := watchWrites(lab)
	replaceAgain(t, lab)
	if err := admit(lab); err != nil {
		t.Fatalf("AdmitCustomers: %v", err)
	}
	requireHeldThenOpened(t, writes)
}

func requireHeldThenOpened(t *testing.T, writes *clusterWrites) {
	t.Helper()
	if len(writes.seen) != 2 || writes.seen[0] != "shut=true events=OFF" || writes.seen[1] != "shut=false events=" {
		t.Errorf("the cluster was written as %q", writes.seen)
	}
}

func TestANewProjectIsRestoredWithEventsOffAndGivenThemBack(t *testing.T) {
	lab := newMySQLAdapterLab(t, sourceKeys()...)
	lab.restoreReady(t)
	writes := watchWrites(lab)
	lab.shut.statements = nil
	if _, err := lab.adapter.Restore(context.Background(), lab.source, restoreRequest(domain.RestoreRequest{TargetTime: zoned(at(7, 30))})); err != nil {
		t.Fatalf("Restore: %v", err)
	}
	if len(writes.seen) == 0 || writes.seen[0] != "shut=false events=OFF" {
		t.Errorf("created as %q", writes.seen)
	}
	requireOwnSettings(t, lab, restoredClusterKey, k8s.MySQLConfigName(domain.NewInfraNames(restoredProject)))
	if !slices.Contains(lab.shut.statements, mysqlSchedulerSQL) {
		t.Errorf("handed over without seeing events on: %q", lab.shut.statements)
	}
}

func TestANewProjectWithAReplayGetsEventsBackAsItIsAdmitted(t *testing.T) {
	lab := newMySQLShipLab(t)
	lab.ship(t)
	lab.restoreReady(t)
	writes := watchWrites(lab.mysqlAdapterLab)
	if _, err := lab.adapter.Restore(context.Background(), lab.source, restoreRequest(domain.RestoreRequest{TargetTime: zoned(at(12, 45))})); err != nil {
		t.Fatalf("Restore: %v", err)
	}
	requireHeldThenOpened(t, writes)
}

// movePlan gives the database's settings a name of their own, as a plan move does (EXC-1244).
func movePlan(t *testing.T, lab *mysqlAdapterLab) string {
	t.Helper()
	tier := config.TierConfig{Instances: 1, StorageSize: "20Gi", MaxStorageSize: "100Gi", CPU: "1", Memory: "2Gi"}
	if err := lab.mysql.SetPlan(context.Background(), mysqlSourceNS, mysqlSourceProject, tier, "20Gi"); err != nil {
		t.Fatalf("SetPlan: %v", err)
	}
	return settingsNamed(lab, sourceClusterKey)
}

// The restore, and then the safety copy put back: neither removes the database and cannot go on.
func TestARestoreAfterAPlanMove(t *testing.T) {
	for _, leftover := range []bool{false, true} {
		t.Run(fmt.Sprintf("old settings left behind=%v", leftover), func(t *testing.T) {
			lab := newMySQLAdapterLab(t, sourceKeys()...)
			lab.liveSourceCluster(t)
			old := lab.mock.CRDs[sourceSettingsKey].DeepCopy()
			own := movePlan(t, lab)
			if leftover {
				lab.mock.CRDs[sourceSettingsKey] = old
			}
			for try := 1; try <= 2; try++ {
				replaceAgain(t, lab)
				if got := eventsSetting(lab.mock, lab.mock.CRDs[sourceClusterKey]); got != "OFF" {
					t.Fatalf("try %d: the settings the cluster reads have event_scheduler %q", try, got)
				}
			}
			if err := admit(lab); err != nil {
				t.Fatalf("AdmitCustomers: %v", err)
			}
			requireOwnSettings(t, lab, sourceClusterKey, own)
		})
	}
}

// A run that died after the removal is retried from the saved definition, with no cluster left to read.
func TestARetryFromTheSavedDefinitionKeepsEventsOff(t *testing.T) {
	lab, kube := removalLab(t, 1)
	own := settingsNamed(lab, sourceClusterKey)
	if err := replaceInPlace(lab); err == nil {
		t.Fatal("want the first run to die after the removal")
	}
	if _, there := lab.mock.CRDs[sourceClusterKey]; there {
		t.Fatal("want no cluster left")
	}
	kube.refuse = 0
	replaceAgain(t, lab)
	if got := eventsSetting(lab.mock, lab.mock.CRDs[sourceClusterKey]); got != "OFF" {
		t.Fatalf("event_scheduler %q", got)
	}
	if err := admit(lab); err != nil {
		t.Fatalf("AdmitCustomers: %v", err)
	}
	requireOwnSettings(t, lab, sourceClusterKey, own)
}

// Nothing is removed where events could not be kept off.
func TestNothingIsRemovedWhereEventsCannotBeHeld(t *testing.T) {
	for name, broken := range map[string]func(*mysqlAdapterLab){
		"the settings cannot be written": func(lab *mysqlAdapterLab) {
			lab.adapter.kube = &refusing{KubeClient: lab.mock, mock: lab.mock, gvr: k8s.ConfigMapGVR}
		},
		"the settings are not there": func(lab *mysqlAdapterLab) { delete(lab.mock.CRDs, sourceSettingsKey) },
		"the cluster names no settings": func(lab *mysqlAdapterLab) {
			unstructured.RemoveNestedField(lab.mock.CRDs[sourceClusterKey].Object, "spec", "mysqlConfigMapName")
		},
	} {
		t.Run(name, func(t *testing.T) {
			lab := newMySQLAdapterLab(t, sourceKeys()...)
			lab.liveSourceCluster(t)
			broken(lab)
			if err := replaceInPlace(lab); !errors.Is(err, ErrDatabaseNotReplaced) {
				t.Fatalf("ReplaceDatabase = %v", err)
			}
			if slices.Contains(lab.mock.Calls, "DeleteCRD:"+sourceClusterKey) {
				t.Error("the database was removed")
			}
		})
	}
}

// refusing refuses every write of one kind, as a right taken away or a full disk under the API server does.
type refusing struct {
	k8s.KubeClient
	mock *k8s.MockClient
	gvr  schema.GroupVersionResource
}

var errForbidden = errors.New("forbidden")

func (k *refusing) ApplyCRD(ctx context.Context, gvr schema.GroupVersionResource, ns string, o *unstructured.Unstructured) error {
	if gvr == k.gvr {
		return errForbidden
	}
	return k.mock.ApplyCRD(ctx, gvr, ns, o)
}

func (k *refusing) UpdateCRD(ctx context.Context, gvr schema.GroupVersionResource, ns string, o *unstructured.Unstructured) error {
	if gvr == k.gvr {
		return errForbidden
	}
	return k.mock.UpdateCRD(ctx, gvr, ns, o)
}

// removalThen counts the writes made once the old cluster is gone and refuses one of them.
type removalThen struct {
	k8s.KubeClient
	mock           *k8s.MockClient
	removed        bool
	writes, refuse int
}

func (k *removalThen) refused() error {
	if !k.removed {
		return nil
	}
	k.writes++
	if k.writes == k.refuse {
		return errForbidden
	}
	return nil
}

func (k *removalThen) DeleteCRD(ctx context.Context, gvr schema.GroupVersionResource, ns, name string) error {
	if gvr == k8s.MOCOClusterGVR && !k.removed {
		k.removed = true
		return k.mock.DeleteCRD(ctx, gvr, ns, name)
	}
	if err := k.refused(); err != nil {
		return err
	}
	return k.mock.DeleteCRD(ctx, gvr, ns, name)
}

// The MySQL cluster is removed with the version it was read at (EXC-1395).
func (k *removalThen) DeleteCRDUnchanged(ctx context.Context, gvr schema.GroupVersionResource, ns string, o *unstructured.Unstructured) error {
	return k.DeleteCRD(ctx, gvr, ns, o.GetName())
}

func (k *removalThen) ApplyCRD(ctx context.Context, gvr schema.GroupVersionResource, ns string, o *unstructured.Unstructured) error {
	if err := k.refused(); err != nil {
		return err
	}
	return k.mock.ApplyCRD(ctx, gvr, ns, o)
}

func (k *removalThen) UpdateCRD(ctx context.Context, gvr schema.GroupVersionResource, ns string, o *unstructured.Unstructured) error {
	if err := k.refused(); err != nil {
		return err
	}
	return k.mock.UpdateCRD(ctx, gvr, ns, o)
}

func (k *removalThen) DeleteSecret(ctx context.Context, ns, name string) error {
	if err := k.refused(); err != nil {
		return err
	}
	return k.mock.DeleteSecret(ctx, ns, name)
}

// removalLab is a lab whose writes after the removal are counted, one of them refused (0: none).
func removalLab(t *testing.T, refuse int) (*mysqlAdapterLab, *removalThen) {
	t.Helper()
	lab := newMySQLAdapterLab(t, sourceKeys()...)
	lab.liveSourceCluster(t)
	kube := &removalThen{KubeClient: lab.mock, mock: lab.mock, refuse: refuse}
	useKube(lab, kube)
	return lab, kube
}

// Each step after the removal is refused in turn. Whatever is left, the next replace (the safety copy put
// back, or a retry) works, and what it built reads events off until it is admitted.
func TestEveryStepAfterTheRemovalRefused(t *testing.T) {
	clean, counted := removalLab(t, 0)
	replaceAgain(t, clean)
	if counted.writes == 0 {
		t.Fatal("no step was counted")
	}
	for step := 1; step <= counted.writes; step++ {
		t.Run(fmt.Sprint("step ", step), func(t *testing.T) {
			lab, kube := removalLab(t, step)
			own := settingsNamed(lab, sourceClusterKey)
			err := replaceInPlace(lab)
			t.Logf("refused: %v", err)
			if cluster, there := lab.mock.CRDs[sourceClusterKey]; there && eventsSetting(lab.mock, cluster) != "OFF" {
				t.Fatalf("a rebuilt cluster with events on: %v", err)
			}
			kube.refuse = 0
			replaceAgain(t, lab)
			if err := admit(lab); err != nil {
				t.Fatalf("AdmitCustomers: %v", err)
			}
			requireOwnSettings(t, lab, sourceClusterKey, own)
		})
	}
}

// refusingPods refuses the n-th batch sent to a server.
type refusingPods struct {
	*writablePods
	batches, refuse int
}

func (p *refusingPods) StreamExecInPod(ctx context.Context, ns, pod, container string, cmd []string, stdin io.Reader, stdout io.Writer) error {
	p.batches++
	if p.batches == p.refuse {
		return errForbidden
	}
	return p.writablePods.StreamExecInPod(ctx, ns, pod, container, cmd, stdin, stdout)
}

func TestEveryServerStepAfterTheRemovalRefused(t *testing.T) {
	clean, _ := removalLab(t, 0)
	counted := &refusingPods{writablePods: clean.shut}
	clean.adapter.SetPodStreamer(counted)
	replaceAgain(t, clean)
	if counted.batches == 0 {
		t.Fatal("no step was counted")
	}
	for step := 1; step <= counted.batches; step++ {
		t.Run(fmt.Sprint("batch ", step), func(t *testing.T) {
			lab, _ := removalLab(t, 0)
			own := settingsNamed(lab, sourceClusterKey)
			pods := &refusingPods{writablePods: lab.shut, refuse: step}
			lab.adapter.SetPodStreamer(pods)
			err := replaceInPlace(lab)
			t.Logf("refused: %v", err)
			pods.refuse = 0
			replaceAgain(t, lab)
			if err := admit(lab); err != nil {
				t.Fatalf("AdmitCustomers: %v", err)
			}
			requireOwnSettings(t, lab, sourceClusterKey, own)
		})
	}
}

// The safety copy put back needs no write of settings: a right lost meanwhile does not stop it.
func TestPuttingTheCopyBackNeedsNoNewSettings(t *testing.T) {
	lab := replacedLab(t)
	lab.adapter.kube = &refusing{KubeClient: lab.mock, mock: lab.mock, gvr: k8s.ConfigMapGVR}
	replaceAgain(t, lab)
}

func TestAdmissionStopsShutWhereItCannotBeDone(t *testing.T) {
	for name, tc := range map[string]struct {
		broken func(*mysqlAdapterLab)
		// sent: the opening write left this server. It may still land, so the database counts as opened.
		sent bool
	}{
		"the opening write is refused": {func(lab *mysqlAdapterLab) { lab.mock.UpdateCRDError = errForbidden }, true},
		"its own settings are gone":    {func(lab *mysqlAdapterLab) { delete(lab.mock.CRDs, sourceSettingsKey) }, false},
	} {
		t.Run(name, func(t *testing.T) {
			lab := replacedLab(t)
			tc.broken(lab)
			if err := admit(lab); err == nil || errors.Is(err, errOpenedUnfinished) != tc.sent {
				t.Fatalf("AdmitCustomers = %v, counted as opened want %v", err, tc.sent)
			}
			cluster := lab.mock.CRDs[sourceClusterKey]
			if !k8s.ShutForRestore(cluster) || eventsSetting(lab.mock, cluster) != "OFF" {
				t.Errorf("shut %v, events %q", k8s.ShutForRestore(cluster), eventsSetting(lab.mock, cluster))
			}
		})
	}
}

// The restart never reaches the server: the database is open, and the restore does not call itself done.
func TestTheServerMustRunEventsBeforeAdmissionIsDone(t *testing.T) {
	lab := replacedLab(t)
	lab.shut.offPod = k8s.MySQLPodName(lab.source.Infra, 0)
	if err := admit(lab); !errors.Is(err, errOpenedUnfinished) || !strings.Contains(err.Error(), "events") {
		t.Fatalf("AdmitCustomers = %v", err)
	}
}

// The recovery pass closes its record only when the server has restarted with events on. It switches nothing:
// a server that restarted on its old settings would have them off again.
func TestThePassDoesNotFinishBeforeTheServerRunsEvents(t *testing.T) {
	lab := replacedLab(t)
	lab.shut.offPod = k8s.MySQLPodName(lab.source.Infra, 0)
	_ = admit(lab)
	lab.shut.statements = nil
	if err := lab.adapter.FinishOpening(context.Background(), lab.source); err == nil {
		t.Fatal("called finished with the server still on events off")
	}
	for _, statement := range lab.shut.statements {
		if strings.Contains(statement, "SET GLOBAL event_scheduler") {
			t.Errorf("switched: %q", statement)
		}
	}
	lab.shut.offPod = ""
	if err := lab.adapter.FinishOpening(context.Background(), lab.source); err != nil {
		t.Fatalf("FinishOpening once it restarted: %v", err)
	}
}

// All the data is there and MOCO was told to restart: a late restart does not delete the new project.
func TestANewProjectWhoseRestartIsLateIsKept(t *testing.T) {
	replayed := newMySQLShipLab(t)
	replayed.ship(t)
	replayed.pods.scheduler = "OFF"
	alone := newMySQLAdapterLab(t, sourceKeys()...)
	alone.shut.scheduler = "OFF"
	for name, tc := range map[string]struct {
		lab  *mysqlAdapterLab
		hour int
	}{"restored by MOCO alone": {alone, 7}, "with a replay": {replayed.mysqlAdapterLab, 12}} {
		t.Run(name, func(t *testing.T) {
			registrar, _ := tc.lab.restoreReady(t)
			req := restoreRequest(domain.RestoreRequest{TargetTime: zoned(at(tc.hour, 45))})
			if _, err := tc.lab.adapter.Restore(context.Background(), tc.lab.source, req); err != nil {
				t.Fatalf("Restore: %v", err)
			}
			if slices.Contains(tc.lab.mock.Calls, "DeleteNamespace:"+restoredNS) || len(registrar.calls) != 1 {
				t.Errorf("registered %d times, calls %v", len(registrar.calls), tc.lab.mock.Calls)
			}
			requireOwnSettings(t, tc.lab, restoredClusterKey, k8s.MySQLConfigName(domain.NewInfraNames(restoredProject)))
		})
	}
}

// Events off for good would stop the customer: a copy whose own settings cannot be named again is not handed over.
func TestANewProjectThatCannotBeGivenEventsBackFails(t *testing.T) {
	lab := newMySQLAdapterLab(t, sourceKeys()...)
	registrar, _ := lab.restoreReady(t)
	lab.mock.UpdateCRDError = errForbidden
	if _, err := lab.adapter.Restore(context.Background(), lab.source, restoreRequest(domain.RestoreRequest{TargetTime: zoned(at(7, 30))})); err == nil {
		t.Fatal("a copy with events off was handed over")
	}
	if len(registrar.calls) != 0 {
		t.Errorf("registered %d times", len(registrar.calls))
	}
}

// A scheduler setting the restore did not write stays as it is, and is not waited for.
func TestASchedulerSettingOfSomebodyElseStays(t *testing.T) {
	for _, value := range []string{"OFF", "DISABLED"} {
		t.Run(value, func(t *testing.T) {
			lab := newMySQLAdapterLab(t, sourceKeys()...)
			lab.liveSourceCluster(t)
			own := settingsNamed(lab, sourceClusterKey)
			if err := unstructured.SetNestedField(lab.mock.CRDs[sourceSettingsKey].Object, value, "data", "event_scheduler"); err != nil {
				t.Fatal(err)
			}
			replaceAgain(t, lab)
			lab.shut.scheduler, lab.shut.statements = value, nil
			if err := admit(lab); err != nil {
				t.Fatalf("AdmitCustomers: %v", err)
			}
			if got := settingsNamed(lab, sourceClusterKey); got != own || slices.Contains(lab.shut.statements, mysqlSchedulerSQL) {
				t.Errorf("settings %q, asked %q", got, lab.shut.statements)
			}
			if err := lab.adapter.FinishOpening(context.Background(), lab.source); err != nil || slices.Contains(lab.shut.statements, mysqlSchedulerSQL) {
				t.Errorf("the pass: %v, asked %q", err, lab.shut.statements)
			}
		})
	}
}

// The single host: events are off before the dump is loaded and on again however the script ends.
func TestTheHostScriptSwitchesEventsBackOnWhenTheLoadFails(t *testing.T) {
	for _, tc := range []struct{ name, was, cleanup, want string }{
		{"ON", "ON", "true", "OFF,ON,"}, {"OFF", "OFF", "true", ""}, {"DISABLED", "DISABLED", "true", ""},
		// Events whose time is past could not be removed, so none is let run (EXC-1394).
		{"ON, past events stay", "ON", "false", "OFF,"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			was, want := tc.was, tc.want
			// A mysql that keeps what it is told to set, then a load that fails.
			script := `set -euo pipefail
fake() { case "${@: -1}" in SELECT*) echo ` + was + `;; *) printf '%s,' "${@: -1}" | sed 's/SET GLOBAL event_scheduler = //' ;; esac; }
client=(fake)
past_events_gone() { ` + tc.cleanup + `; }
` + hostMySQLEventsOffShell + `
false`
			said, err := exec.Command("bash", "-c", script).Output()
			if err == nil || string(said) != want {
				t.Errorf("err %v, set %q, want %q", err, said, want)
			}
		})
	}
}

func TestTheHostLoadSwitchesEventsOffBeforeTheDump(t *testing.T) {
	script := hostMySQLLoadScript(hostMySQLLoad{})
	off, load := strings.Index(script, "event_scheduler = OFF"), strings.Index(script, "gunzip -c")
	if off < 0 || load < off {
		t.Errorf("events off at %d, the dump at %d", off, load)
	}
}

// The held copy is written and the removal does not happen, or our server stops there: the running database
// still reads its own settings.
func TestADatabaseThatStaysKeepsItsOwnSettings(t *testing.T) {
	lab := newMySQLAdapterLab(t, sourceKeys()...)
	lab.liveSourceCluster(t)
	own := settingsNamed(lab, sourceClusterKey)
	lab.mock.DeleteCRDError = errForbidden
	if err := replaceInPlace(lab); err == nil {
		t.Fatal("want the removal to fail")
	}
	requireOwnSettings(t, lab, sourceClusterKey, own)
}

// noHeldCopy refuses the write of the settings with events off, and no other.
type noHeldCopy struct {
	k8s.KubeClient
	mock *k8s.MockClient
}

func (k *noHeldCopy) ApplyCRD(ctx context.Context, gvr schema.GroupVersionResource, ns string, o *unstructured.Unstructured) error {
	if value, _, _ := unstructured.NestedString(o.Object, "data", "event_scheduler"); gvr == k8s.ConfigMapGVR && value == "OFF" {
		return errForbidden
	}
	return k.mock.ApplyCRD(ctx, gvr, ns, o)
}

func TestANewProjectWhereEventsCannotBeHeldIsNotRestored(t *testing.T) {
	lab := newMySQLAdapterLab(t, sourceKeys()...)
	registrar, _ := lab.restoreReady(t)
	useKube(lab, &noHeldCopy{KubeClient: lab.mock, mock: lab.mock})
	if _, err := lab.adapter.Restore(context.Background(), lab.source, restoreRequest(domain.RestoreRequest{TargetTime: zoned(at(7, 30))})); err == nil {
		t.Fatal("restored with events running during the load")
	}
	if _, there := lab.mock.CRDs[restoredClusterKey]; there || len(registrar.calls) != 0 {
		t.Errorf("cluster %v, registered %d times", there, len(registrar.calls))
	}
}

// A late restart is forgiven; a run that was told to stop is not.
func TestARunToldToStopDoesNotKeepALateProject(t *testing.T) {
	late := fmt.Errorf(wrappedPair, errOpenedUnfinished, context.Canceled)
	ctx, cancel := context.WithCancel(context.Background())
	if err := lateRestartKept(ctx, &domain.DatabaseInstance{}, late); err != nil {
		t.Errorf("a late restart failed the restore: %v", err)
	}
	cancel()
	if err := lateRestartKept(ctx, &domain.DatabaseInstance{}, late); err == nil {
		t.Error("kept by a run that was told to stop")
	}
}

func TestThePassDoesNotFinishWithoutTheSettings(t *testing.T) {
	lab := replacedLab(t)
	if err := admit(lab); err != nil {
		t.Fatalf("AdmitCustomers: %v", err)
	}
	delete(lab.mock.CRDs, sourceSettingsKey)
	if err := lab.adapter.FinishOpening(context.Background(), lab.source); err == nil {
		t.Error("finished without knowing what the servers should run")
	}
}

// listedEarlier answers FindAll with rows read before the restore that has since left its project stopped.
type listedEarlier struct {
	storage.InstanceStore
	rows []*domain.DatabaseInstance
}

func (s listedEarlier) FindAll() ([]*domain.DatabaseInstance, error) { return s.rows, nil }

// The copies check listed the project as running and reaches it while a restore has left its cluster shut: the
// database's own settings are not named then, and are still needed to open it.
func TestTheCopiesCheckKeepsTheSettingsARestoreHasToGiveBack(t *testing.T) {
	lab := replacedLab(t)
	held := settingsNamed(lab, sourceClusterKey)
	check := NewCopiesReconciler(CopiesReconcilerConfig{Instances: listedEarlier{rows: []*domain.DatabaseInstance{lab.source.Clone()}},
		Kube: lab.mock, Claimer: newInProcessOperationClaimer(), CopiesOn: func(context.Context) bool { return true }})

	if report := check.ReconcileOnce(context.Background()); len(report.Failed) != 0 {
		t.Fatalf("check: %v", report.Failed)
	}
	if _, there := lab.mock.CRDs[sourceSettingsKey]; !there {
		t.Fatal("the database's own settings were deleted")
	}
	if err := admit(lab); err != nil {
		t.Fatalf("AdmitCustomers = %v", err)
	}
	// Once the database reads its own again, the held copy is one more object nothing names.
	if report := check.ReconcileOnce(context.Background()); len(report.Failed) != 0 {
		t.Fatalf("check after: %v", report.Failed)
	}
	if _, there := lab.mock.CRDs[sourceClusterKey[:strings.Index(sourceClusterKey, "/")+1]+held]; there {
		t.Errorf("the held copy %s was left", held)
	}
	requireOwnSettings(t, lab, sourceClusterKey, strings.SplitN(sourceSettingsKey, "/", 2)[1])
}

// Without the named settings the check cannot tell a held copy from any other, so it deletes nothing.
func TestTheCopiesCheckDeletesNothingWhereItCannotReadTheNamedSettings(t *testing.T) {
	lab := replacedLab(t)
	namespace := sourceClusterKey[:strings.Index(sourceClusterKey, "/")+1]
	delete(lab.mock.CRDs, namespace+settingsNamed(lab, sourceClusterKey))
	check := NewCopiesReconciler(CopiesReconcilerConfig{Instances: listedEarlier{rows: []*domain.DatabaseInstance{lab.source.Clone()}},
		Kube: lab.mock, Claimer: newInProcessOperationClaimer(), CopiesOn: func(context.Context) bool { return true }})

	if report := check.ReconcileOnce(context.Background()); len(report.Failed) != 1 {
		t.Errorf("check reported %v, want one failure", report.Failed)
	}
	if _, there := lab.mock.CRDs[sourceSettingsKey]; !there {
		t.Error("the database's own settings were deleted")
	}
}

func TestEventsAreNotGivenBackToAClusterThatCannotBeRead(t *testing.T) {
	lab := newMySQLAdapterLab(t, sourceKeys()...)
	if err := lab.adapter.eventsBack(context.Background(), lab.source, 1); err == nil {
		t.Fatal("answered that events run")
	}
}
