package provisioner

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/pgroles"
)

// A single host hands apps the same restricted owner login Kubernetes does
// (EXC-604): never the container's superuser.

func provisionSingleHost(t *testing.T, engine *fakeEngine, req domain.ProvisioningRequest) *ProvisioningResult {
	t.Helper()
	result, err := NewDockerPostgreSQLProvisioner(engine).Provision(context.Background(), req, testTier, func(domain.ProvisioningStage) {})
	if err != nil {
		t.Fatalf("Provision: %v (calls %v)", err, engine.calls)
	}
	return result
}

func ownerScript(t *testing.T, engine *fakeEngine) string {
	t.Helper()
	for _, script := range engine.stdin {
		if strings.Contains(script, "ALTER DATABASE") {
			return script
		}
	}
	t.Fatalf("no owner login was created; scripts %q", engine.stdin)
	return ""
}

func TestSingleHostHandsBackTheOwnerLoginNotTheSuperuser(t *testing.T) {
	for name, req := range map[string]domain.ProvisioningRequest{
		"postgres":   {ProjectName: "p1", DBType: domain.PostgreSQL, PostgresVersion: "17"},
		"documentdb": dockerDocumentDBRequest(),
	} {
		t.Run(name, func(t *testing.T) {
			engine := newFakeEngine()
			result := provisionSingleHost(t, engine, req)
			if result.Username != "app" {
				t.Fatalf("username %q, want the owner login app", result.Username)
			}
			superuserPassword := engine.specs["excalibase-p1-postgres"].Env["POSTGRES_PASSWORD"]
			if superuserPassword == "" || result.Password == superuserPassword {
				t.Fatal("the superuser password must never be handed back")
			}
			if len(result.Password) < 32 {
				t.Fatalf("owner password is %d chars", len(result.Password))
			}
			script := ownerScript(t, engine)
			for _, want := range []string{`CREATE ROLE "app" LOGIN NOSUPERUSER`, "PASSWORD 'SCRAM-SHA-256$", `ALTER DATABASE "app" OWNER TO "app"`} {
				if !strings.Contains(script, want) {
					t.Fatalf("owner script lacks %q:\n%s", want, script)
				}
			}
			if strings.Contains(script, result.Password) {
				t.Fatal("the owner script carries the plaintext password")
			}
		})
	}
}

func TestSingleHostOwnerIsTheRequestedMasterUsername(t *testing.T) {
	engine := newFakeEngine()
	result := provisionSingleHost(t, engine, domain.ProvisioningRequest{
		ProjectName: "p1", DBType: domain.PostgreSQL, PostgresVersion: "17", MasterUsername: "shop_owner", DatabaseName: "shop",
	})
	if result.Username != "shop_owner" {
		t.Fatalf("username %q", result.Username)
	}
	if !strings.Contains(ownerScript(t, engine), `ALTER DATABASE "shop" OWNER TO "shop_owner"`) {
		t.Fatal("the requested owner does not own the database")
	}
}

func TestSingleHostRefusesAPlatformRoleAsOwnerBeforeAnyContainer(t *testing.T) {
	for _, owner := range []string{"excalibase_app", "cdc_watcher", "auth_admin", "postgres", "documentdb_gateway", "Bad-Name"} {
		engine := newFakeEngine()
		_, err := NewDockerPostgreSQLProvisioner(engine).Provision(context.Background(), domain.ProvisioningRequest{
			ProjectName: "p1", DBType: domain.PostgreSQL, PostgresVersion: "17", MasterUsername: owner,
		}, testTier, func(domain.ProvisioningStage) {})
		if err == nil {
			t.Fatalf("owner %q was accepted", owner)
		}
		if len(engine.specs) != 0 {
			t.Fatalf("owner %q: a container was created before the refusal", owner)
		}
	}
}

// The superuser is the platform's, over the socket only: no password opens it
// from the network, as CloudNativePG keeps superuser access off (EXC-604).
func TestSingleHostRejectsTheSuperuserOverTheNetwork(t *testing.T) {
	engine := newFakeEngine()
	provisionSingleHost(t, engine, domain.ProvisioningRequest{ProjectName: "p1", DBType: domain.PostgreSQL, PostgresVersion: "17"})
	found := false
	for _, script := range engine.stdin {
		if strings.Contains(script, "host all postgres all reject") && strings.Contains(script, "pg_reload_conf") {
			found = true
		}
	}
	if !found {
		t.Fatalf("pg_hba was not told to reject the superuser; scripts %q", engine.stdin)
	}
	hba := DocumentDBHBA("app", "app")
	reject, catchAll := slices.Index(hba, "host all postgres all reject"), slices.Index(hba, "host all all all scram-sha-256")
	if reject < 0 || reject > catchAll {
		t.Fatalf("a DocumentDB database lets the superuser in over the network: %v", hba)
	}
}

// An owner password is handed to CLIs (psql, mongosh, mysql) as an argument
// value; a leading '-' reads as an option there.
func TestOwnerPasswordIsLongHex(t *testing.T) {
	for range 200 {
		password := NewOwnerPassword()
		if len(password) != 64 || strings.Trim(password, "0123456789abcdef") != "" {
			t.Fatalf("owner password %d chars, not lowercase hex", len(password))
		}
	}
}

// The read-only login reaches only the project's database on a single host
// too (EXC-675): each line is put first, so the reject is written before the
// admit for the admit to end up above it.
func TestSingleHostKeepsTheReaderToTheProjectDatabase(t *testing.T) {
	engine := newFakeEngine()
	provisionSingleHost(t, engine, domain.ProvisioningRequest{ProjectName: "p1", DBType: domain.PostgreSQL, PostgresVersion: "17", DatabaseName: "shop"})
	admit, reject := pgroles.ReaderHBA("host", "shop")[0], pgroles.ReaderHBA("host", "shop")[1]
	for _, script := range engine.stdin {
		if strings.Contains(script, admit) {
			if strings.Index(script, reject) < strings.Index(script, admit) {
				return
			}
			t.Fatalf("the reject would end up above the admit: %s", script)
		}
	}
	t.Fatalf("pg_hba was not told to keep the reader to its database; scripts %q", engine.stdin)
}

func TestDocumentDBKeepsTheReaderToItsDatabase(t *testing.T) {
	hba := DocumentDBHBA("app", "shop")
	lines := pgroles.ReaderHBA("host", "shop")
	admit, reject, catchAll := slices.Index(hba, lines[0]), slices.Index(hba, lines[1]), slices.Index(hba, "host all all all scram-sha-256")
	if admit < 0 || reject < admit || catchAll < reject {
		t.Fatalf("reader lines out of place: %v", hba)
	}
}

func TestOwnerStatementSilencesTheServerLogBeforeItNamesAVerifier(t *testing.T) {
	engine := newFakeEngine()
	prov := NewDockerPostgreSQLProvisioner(engine)
	if _, err := prov.createOwner(context.Background(), "container", "app", "shop_owner"); err != nil {
		t.Fatalf("createOwner: %v", err)
	}
	if len(engine.stdin) != 1 {
		t.Fatalf("statements = %d", len(engine.stdin))
	}
	quiet, verifier := strings.Index(engine.stdin[0], pgroles.QuietSessionSQL()), strings.Index(engine.stdin[0], "SCRAM-SHA-256$")
	if quiet < 0 || verifier < 0 || quiet > verifier {
		t.Error("the owner statement names a verifier before silencing the server log")
	}
}

// A single host made before previews read the database gets the group lines first, the reject written before the
// admit so the admit ends up above it, and a reload.
func TestReaderGroupFenceScriptPutsTheGroupLinesFirstAndReloads(t *testing.T) {
	script := ReaderGroupFenceScript("shop")
	lines := pgroles.ReaderHBA("host", "shop")
	if !strings.Contains(script, "+"+pgroles.ReaderRole) || strings.Index(script, lines[1]) > strings.Index(script, lines[0]) || !strings.Contains(script, "pg_reload_conf") {
		t.Fatalf("script:\n%s", script)
	}
}
