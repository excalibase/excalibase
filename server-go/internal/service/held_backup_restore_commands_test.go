package service

import (
	"os/exec"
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
			cmd := format.restore(inst, "ab12cd34", 0)
			if err := engineproxy.CheckExecCommand(execBody(t, cmd), false); err != nil {
				t.Errorf("the proxy refuses the restore command %q: %v", cmd, err)
			}
			if len(cmd) != 3 || !strings.Contains(cmd[2], "mark=ab12cd34;") {
				t.Errorf("the mark travels inside the script: %q", cmd)
			}
		}
	}
}

func TestAPostgresRestoreLoadsTheNewDatabaseAsANonSuperuserMemberOfTheAppRole(t *testing.T) {
	cmd := heldPgDumpFormat.restore(heldRestoreTarget(domain.PostgreSQL, domain.ModeK8s), "m", 0)
	words := heldScriptWords(t, cmd)
	for _, want := range []string{"-d", "newdb", "--no-owner", "--role=excalibase_app", "--exclude-schema=auth", "--exclude-schema=excalibase", "--exclude-schema=excalibase_cdc", "--exclude-schema=excalibase_claim"} {
		if !slices.Contains(words, want) {
			t.Errorf("pg_restore lacks %q: %q", want, words)
		}
	}
	if slices.Contains(words, "--create") || slices.Contains(words, "-C") || slices.Contains(words, "--clean") {
		t.Errorf("a restore never creates or drops a database, it loads the new one: %q", words)
	}
	script := cmd[2]
	if !strings.Contains(script, `pg_restore -h 127.0.0.1 -U "$login" -L "$keep"`) || strings.Contains(script, "pg_restore -U postgres") {
		t.Errorf("archive SQL must never run in the superuser's session: %q", script)
	}
	if strings.Contains(script, "-v pw=") || !strings.Contains(script, "SET log_statement = 'none'") {
		t.Errorf("the login's password never goes on a command line, and the statement that sets it is not logged: %q", script)
	}
	if strings.Contains(script, "owner_newdb") || !strings.Contains(script, `GRANT :"app" TO :"login"`) {
		t.Errorf("the login joins the app role, never the project's owner login: %q", script)
	}
	if !strings.Contains(script, "NOSUPERUSER") || !strings.Contains(script, "VALID UNTIL") || !strings.Contains(script, "DROP ROLE IF EXISTS") || !strings.Contains(script, "REASSIGN OWNED BY") || !strings.Contains(script, "DROP OWNED BY") {
		t.Errorf("the throwaway login is no superuser, expires, and is dropped: %q", script)
	}
}

func TestAMySQLRestoreReadsTheGzippedDumpIntoTheNewDatabaseOnly(t *testing.T) {
	cmd := heldMySQLDumpFormat.restore(heldRestoreTarget(domain.MySQL, domain.ModeDocker), "m", 0)
	words := heldScriptWords(t, cmd)
	if !slices.Contains(words, "--database=newdb") || !strings.Contains(cmd[2], "gzip -dc | sed") || cmd[0] != "bash" {
		t.Errorf("mysql restore: %q", cmd)
	}
	if !strings.Contains(cmd[2], "| mysql --binary-mode") {
		t.Errorf("the client's own commands (\\! and system) must be off for the dump: %q", cmd[2])
	}
}

func rewriteDefiners(t *testing.T, dump string) string {
	t.Helper()
	cmd := exec.Command("sed", "-E", heldMySQLDefinerSed)
	cmd.Stdin = strings.NewReader(dump)
	got, runErr := cmd.CombinedOutput()
	if runErr != nil {
		t.Fatalf("sed: %v: %s", runErr, got)
	}
	return string(got)
}

func TestTheMySQLRestoreRewritesEveryDefinerButNeverADataRow(t *testing.T) {
	const app = "`admin`@`%`"
	dump := "/*!50017 DEFINER=`olduser`@`10.0.%`*/ /*!50003 TRIGGER t BEFORE INSERT ON x FOR EACH ROW SET NEW.a=1 */;;\n" +
		"/*!50013 DEFINER=`root`@`localhost` SQL SECURITY DEFINER */\n" +
		"CREATE DEFINER=`we``ird`@`h` PROCEDURE p() BEGIN END;\n" +
		"INSERT INTO `notes` VALUES (1,'DEFINER=`a`@`b` stays a customer's text');\n"
	got := rewriteDefiners(t, dump)
	lines := strings.Split(got, "\n")
	for _, line := range lines[:3] {
		if !strings.Contains(line, "DEFINER="+app) || strings.Contains(line, "olduser") || strings.Contains(line, "root") || strings.Contains(line, "we``ird") {
			t.Errorf("definer not rewritten: %q", line)
		}
	}
	if lines[3] != "INSERT INTO `notes` VALUES (1,'DEFINER=`a`@`b` stays a customer's text');" {
		t.Errorf("a data row is customer data and is never rewritten: %q", lines[3])
	}
}

func TestADocumentDBHeldBackupHasNoRestoreCommand(t *testing.T) {
	if heldBaseBackupFormat.restore != nil {
		t.Fatal("a whole-server copy is not restorable into a new database yet")
	}
}

func TestAPostgresRestoreChecksTheVolumeForTheRecordedSizeBeforeSpooling(t *testing.T) {
	cmd := heldPgDumpFormat.restore(heldRestoreTarget(domain.PostgreSQL, domain.ModeK8s), "m", 123456)
	script := cmd[2]
	if !strings.Contains(script, "size=123456;") || strings.Index(script, heldNoSpaceText) > strings.Index(script, `cat > "$spool"`) {
		t.Errorf("the space check comes first and knows the size: %q", script)
	}
}
