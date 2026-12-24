package provisioner

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
)

func pausedMySQL() *domain.DatabaseInstance {
	return &domain.DatabaseInstance{ProjectID: "p1", DBType: domain.MySQL, MySQLVersion: config.DefaultMySQLVersion(),
		Namespace: MySQLContainerName("p1")}
}

func mysqlWithData(t *testing.T) *fakeEngine {
	t.Helper()
	engine := newFakeEngine()
	if err := engine.CreateVolume(context.Background(), MySQLVolumeName("p1"), "p1"); err != nil {
		t.Fatal(err)
	}
	return engine
}

// EXC-1288: a MySQL database whose stopped container was removed is set up again over its data volume.
func TestMySQLBringBackCreatesTheRemovedContainerOverItsDataVolume(t *testing.T) {
	engine := mysqlWithData(t)
	id, err := newTestDockerMySQL(engine).BringBack(context.Background(), pausedMySQL(), testTier)
	name := MySQLContainerName("p1")
	if err != nil || id != name {
		t.Fatalf("id %q: %v", id, err)
	}
	if engine.specs[name].DataVolumeName != MySQLVolumeName("p1") || engine.indexOf("start:"+name) < 0 {
		t.Fatalf("spec %+v calls %v", engine.specs[name], engine.calls)
	}
}

func TestMySQLBringBackLeavesAContainerThatIsThere(t *testing.T) {
	engine := mysqlWithData(t)
	engine.containers[MySQLContainerName("p1")] = &fakeContainer{}
	id, err := newTestDockerMySQL(engine).BringBack(context.Background(), pausedMySQL(), testTier)
	if err != nil || id != "" || slices.ContainsFunc(engine.calls, func(c string) bool { return strings.HasPrefix(c, "create:") }) {
		t.Fatalf("id %q err %v calls %v", id, err, engine.calls)
	}
}

func TestMySQLBringBackWithNoDataVolumeSaysTheDataIsGone(t *testing.T) {
	engine := newFakeEngine()
	id, err := newTestDockerMySQL(engine).BringBack(context.Background(), pausedMySQL(), testTier)
	if id != "" || !errors.Is(err, domain.ErrDatabaseDataGone) || len(engine.specs) != 0 {
		t.Fatalf("id %q err %v calls %v", id, err, engine.calls)
	}
}

func TestMySQLBringBackThatFailsKeepsTheData(t *testing.T) {
	engine := mysqlWithData(t)
	engine.failOn = "start:" + MySQLContainerName("p1")
	if _, err := newTestDockerMySQL(engine).BringBack(context.Background(), pausedMySQL(), testTier); err == nil {
		t.Fatal("want the start's failure")
	}
	if !engine.volumes[MySQLVolumeName("p1")] || len(engine.containers) != 0 {
		t.Fatalf("calls %v, volumes %v", engine.calls, engine.volumes)
	}
}
