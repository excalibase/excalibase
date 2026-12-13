package service

import (
	"slices"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/engineproxy"
)

func heldRestoreTarget(engine domain.DatabaseType, mode domain.DeploymentMode) *domain.DatabaseInstance {
	inst := heldTestInstance(mode)
	inst.DBType = engine
	inst.DatabaseName = "newdb"
	inst.Username = "owner_newdb"
	return inst
}

func TestEveryHeldRestoreCommandPassesTheRealEngineProxyCheck(t *testing.T) {
	for _, mode := range heldModes {
		for _, engine := range []domain.DatabaseType{domain.PostgreSQL, domain.MySQL} {
			inst := heldRestoreTarget(engine, mode)
			format, ok := heldFormatOf(inst)
			if !ok || format.restore == nil {
				t.Fatalf("%s %s has no restore command", engine, mode)
			}
			cmd := format.restore(inst, "ab12cd34")
			if err := engineproxy.CheckExecCommand(execBody(t, cmd), false); err != nil {
				t.Errorf("the proxy refuses the restore command %q: %v", cmd, err)
			}
			if len(cmd) != 3 || !strings.Contains(cmd[2], "mark=ab12cd34;") {
				t.Errorf("the mark travels inside the script: %q", cmd)
			}
		}
	}
}

func TestAPostgresRestoreLoadsTheNewDatabaseAsItsOwnerWithoutTheOldOwners(t *testing.T) {
	cmd := heldPgDumpFormat.restore(heldRestoreTarget(domain.PostgreSQL, domain.ModeK8s), "m")
	words := heldScriptWords(t, cmd)
	for _, want := range []string{"-U", defaultPostgresSuperuser, "-d", "newdb", "--no-owner", "--role=owner_newdb"} {
		if !slices.Contains(words, want) {
			t.Errorf("pg_restore lacks %q: %q", want, words)
		}
	}
	if slices.Contains(words, "--create") || slices.Contains(words, "-C") {
		t.Errorf("a restore never creates or drops a database, it loads the new one: %q", words)
	}
}

func TestAMySQLRestoreReadsTheGzippedDumpIntoTheNewDatabaseOnly(t *testing.T) {
	cmd := heldMySQLDumpFormat.restore(heldRestoreTarget(domain.MySQL, domain.ModeDocker), "m")
	words := heldScriptWords(t, cmd)
	if !slices.Contains(words, "--database=newdb") || !strings.Contains(cmd[2], "gzip -dc | mysql") || cmd[0] != "bash" {
		t.Errorf("mysql restore: %q", cmd)
	}
}

func TestADocumentDBHeldBackupHasNoRestoreCommand(t *testing.T) {
	if heldBaseBackupFormat.restore != nil {
		t.Fatal("a whole-server copy is not restorable into a new database yet")
	}
}
