package main

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/service"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// EXC-1244: the settings of a plan have their own name, and the one cluster write that changes the size
// and the disk also names them, so mysqld never starts with one plan's settings on another's size.

const smallSetting = "innodb_buffer_pool_size"

func fixedSettingsName() string { return k8s.MySQLConfigName(domain.NewInfraNames(matrixProjectA)) }

// settingsObjects is every settings object of the database.
func (l *halfwayLab) settingsObjects() []string {
	var names []string
	for key := range l.mock.CRDs {
		if name, ok := strings.CutPrefix(key, settingsKeyPrefix); ok && strings.HasPrefix(name, fixedSettingsName()) {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	return names
}

func (l *halfwayLab) putSettings(name, key, value string) {
	l.t.Helper()
	object := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "v1", "kind": "ConfigMap",
		"metadata": map[string]any{"name": name, "namespace": "ns-mysql"}, "data": map[string]any{key: value}}}
	if err := l.mock.ApplyCRD(context.Background(), k8s.ConfigMapGVR, "ns-mysql", object); err != nil {
		l.t.Fatal(err)
	}
}

func (l *halfwayLab) requireOwnSettings() {
	l.t.Helper()
	if l.named() == fixedSettingsName() || strings.Contains(l.settings(), smallSetting) {
		l.t.Errorf("the cluster names %q with %s", l.named(), l.settings())
	}
	if objects := l.settingsObjects(); !slices.Equal(objects, []string{l.named()}) {
		l.t.Errorf("settings objects %v, the cluster names %q", objects, l.named())
	}
}

// failuresOfTheCheck is what one pass says of this database.
func (l *halfwayLab) failuresOfTheCheck() []error {
	return slices.DeleteFunc(l.checkCopies().Failed, func(err error) bool { return !strings.Contains(err.Error(), matrixProjectA) })
}

// The database here was made with the one fixed name.
func TestMySQLPlanMoveSwitchesTheSettingsWithTheSizeInOneWrite(t *testing.T) {
	lab := newHalfwayLab(t)
	before := lab.settings()
	writes := 0
	lab.kube.clusterWrite = func(write func() error) error {
		writes++
		if lab.named() != fixedSettingsName() || lab.settings() != before {
			t.Errorf("before the write the old size already has %q: %s", lab.named(), lab.settings())
		}
		return write()
	}
	lab.requireMoved(lab.standard())
	if writes != 1 {
		t.Errorf("%d cluster writes", writes)
	}
	lab.requireOwnSettings()
	// A later growth changes the disk and leaves the settings named.
	named := lab.named()
	lab.kube.clusterWrite = nil
	if code, got := lab.grow(mcpDevPAT, matrixProjectA, "60Gi"); code != http.StatusOK || lab.named() != named {
		t.Errorf("growth: %d %v, settings %q", code, got, lab.named())
	}
}

func (l *halfwayLab) requireSettingsObjects(kept []string, removed string) {
	l.t.Helper()
	if _, there := l.mock.CRDs[settingsKeyPrefix+removed]; there {
		l.t.Errorf("%s is still there", removed)
	}
	for _, name := range kept {
		if _, there := l.mock.CRDs[settingsKeyPrefix+name]; !there {
			l.t.Errorf("%s was removed", name)
		}
	}
}

// What a write leaves behind is removed by the next move or the periodic check; nothing else is.
func TestMySQLSettingsLeftOverAreRemoved(t *testing.T) {
	leftover := fixedSettingsName() + "-0123456789"
	others := []string{"app-config", "moco-" + fixedSettingsName() + ".1a2b3c4d", fixedSettingsName() + "-of-an-app"}
	removers := map[string]func(*halfwayLab){
		"the next move": func(l *halfwayLab) { l.requireMoved(l.standard()) },
		"the periodic check": func(l *halfwayLab) {
			if failed := l.failuresOfTheCheck(); len(failed) != 0 {
				l.t.Error(failed)
			}
		},
	}
	for name, remove := range removers {
		t.Run(name, func(t *testing.T) {
			lab := newHalfwayLab(t)
			lab.putSettings(leftover, "old", "1")
			for _, other := range others {
				lab.putSettings(other, "kept", "1")
			}
			remove(lab)
			lab.requireSettingsObjects(append(others, lab.named()), leftover)
		})
	}
}

// Old settings that cannot be listed or removed do not fail a move that is done.
func TestMySQLPlanMoveWhenOldSettingsCannotBeRemoved(t *testing.T) {
	cases := map[string]func(*halfwayLab){
		"they cannot be listed":  func(l *halfwayLab) { l.kube.settingsList = func() error { return errTimedOut } },
		"they cannot be removed": func(l *halfwayLab) { l.kube.settingsDelete = func() error { return errRefused } },
		"the server dies there":  func(l *halfwayLab) { l.kube.settingsDelete = func() error { panic("the server died") } },
	}
	for name, arrange := range cases {
		t.Run(name, func(t *testing.T) {
			lab := newHalfwayLab(t)
			arrange(lab)
			// The router answers a server that died with an error; every other case is a move that is done.
			if code, got := lab.standard(); (code == http.StatusOK) == (name == "the server dies there") {
				t.Fatalf("%d %v", code, got)
			}
			lab.kube.settingsList, lab.kube.settingsDelete = nil, nil
			if lab.record().Tier != domain.Standard {
				lab.requireMoved(lab.standard())
			}
			lab.checkCopies()
			lab.requireOwnSettings()
		})
	}
}

// The periodic check says when it cannot remove them, and tries again.
func TestMySQLPeriodicCheckReportsSettingsItCannotRemove(t *testing.T) {
	lab := newHalfwayLab(t)
	lab.putSettings(fixedSettingsName()+"-0123456789", "old", "1")
	lab.kube.settingsDelete = func() error { return errRefused }
	if failed := lab.failuresOfTheCheck(); len(failed) != 1 {
		t.Errorf("%v", failed)
	}
}

// Today's main leaves a refused move's settings under the fixed name, on the old size. The next move puts
// that right. A growth is not offered to such a database (it is on Free) and the periodic check rewrites
// nothing.
func TestMySQLSettingsLeftWrongByAnEarlierReleaseArePutRightByTheNextMove(t *testing.T) {
	lab := newHalfwayLab(t)
	lab.putSettings(fixedSettingsName(), "max_connections", "151")
	wrong := lab.settings()
	lab.checkCopies()
	if code, got := lab.grow(mcpDevPAT, matrixProjectA, "60Gi"); code != http.StatusConflict {
		t.Errorf("growth on Free: %d %v", code, got)
	}
	if lab.settings() != wrong {
		t.Errorf("settings %s", lab.settings())
	}
	lab.requireMoved(lab.standard())
	lab.requireOwnSettings()
}

// The record failed and the pod has no server: the repeat asks for no room the cluster does not have.
func TestMySQLPlanMoveRepeatedNeedsNoRoomForWhatTheClusterRuns(t *testing.T) {
	lab := newHalfwayLab(t)
	lab.records.plan = func() error { return errRecordDown }
	if code, got := lab.standard(); code == http.StatusOK {
		t.Fatalf("the move answered %v", got)
	}
	lab.records.plan = nil
	lab.shrinkServers()
	lab.requireMoved(lab.standard())
}

// A cluster that never answers: the write is given up with the caller's time, and nothing changed.
func TestMySQLChangeOfAClusterThatDoesNotAnswer(t *testing.T) {
	for _, change := range []string{"move", "growth"} {
		t.Run(change, func(t *testing.T) {
			lab := newHalfwayLab(t)
			run := func(ctx context.Context) error {
				return lab.svc.ApplyOrgTier(ctx, matrixProjectA, domain.Standard, service.AcceptRestart)
			}
			if change == "growth" {
				lab.record().Tier = domain.Standard
				run = func(ctx context.Context) error { return lab.svc.ResizeStorage(ctx, matrixProjectA, "60Gi") }
			}
			settings, tier := lab.settings(), lab.record().Tier
			ctx, cancel := context.WithCancel(context.Background())
			lab.kube.clusterWrite = func(func() error) error {
				cancel() // the caller's time is up while the write hangs
				<-ctx.Done()
				return ctx.Err()
			}
			if err := run(ctx); err == nil {
				t.Fatal("answered success")
			}
			if lab.disk() != "5Gi" || lab.record().StorageSize != "5Gi" || lab.record().Tier != tier || lab.settings() != settings {
				t.Errorf("cluster %s record %s %s", lab.disk(), lab.record().StorageSize, lab.record().Tier)
			}
			lab.kube.clusterWrite = nil
			if err := run(context.Background()); err != nil {
				t.Errorf("the repeat: %v", err)
			}
		})
	}
}
