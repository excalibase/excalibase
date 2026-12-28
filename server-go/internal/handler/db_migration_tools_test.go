package handler

import (
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/service"
)

// EXC-1371: the lines Prisma and Drizzle need, with the helper database's
// address, rendered once for Studio, the API and MCP.

func openView(requireTLS bool) service.DBEndpointView {
	return service.DBEndpointView{ProjectID: "proj-a1", Enabled: true, Available: true, Host: "db.example.test", Port: 5432,
		RequireTLS: requireTLS, Database: "shop", Username: "app"}
}

func TestMigrationToolsNameTheHelperAndWarn(t *testing.T) {
	got := migrationToolsFor(openView(false))
	if got == nil {
		t.Fatal("no lines")
	}
	for _, want := range []string{
		`DATABASE_URL="postgresql://app:<password>@db.example.test:5432/shop?`,
		`SHADOW_DATABASE_URL="postgresql://app:<password>@db.example.test:5432/shop_shadow?`,
	} {
		if !strings.Contains(got.Env, want) {
			t.Errorf("env %q lacks %q", got.Env, want)
		}
	}
	if !strings.Contains(got.PrismaConfig, `shadowDatabaseUrl: process.env["SHADOW_DATABASE_URL"]`) {
		t.Errorf("config %q", got.PrismaConfig)
	}
	warnings := strings.Join(got.Warnings, " ")
	for _, want := range []string{"empties", "All data will be lost", "P3005"} {
		if !strings.Contains(warnings, want) {
			t.Errorf("warnings %q lack %q", warnings, want)
		}
	}
	for _, want := range []string{"prisma db pull", "prisma migrate diff", "--from-empty", "migration_lock.toml", "prisma migrate resolve --applied"} {
		if !strings.Contains(got.Baseline, want) {
			t.Errorf("baseline %q lacks %q", got.Baseline, want)
		}
	}
}

func TestMigrationToolsVerifyTheServerWhereTLSIsRequired(t *testing.T) {
	got := migrationToolsFor(openView(true))
	if !strings.Contains(got.Env, "sslmode=verify-full&sslrootcert=proj-a1-ca.crt") || !got.NeedsCA {
		t.Errorf("env %q", got.Env)
	}
}

// What a customer is told before pasting: how to write the password, what db
// pull removes, which shell the lines are for and who may connect.
func TestMigrationToolsSayHowToStayOutOfTrouble(t *testing.T) {
	warnings := strings.Join(migrationToolsFor(openView(false)).Warnings, " ")
	for _, want := range []string{"%25", "%2F", "%23", "%3F", "%40", "%3A", "%20", "Commit prisma/schema.prisma", "bash or zsh",
		"excalibase_runtime"} {
		if !strings.Contains(warnings, want) {
			t.Errorf("warnings %q lack %q", warnings, want)
		}
	}
}

// Measured on CloudNativePG: drizzle's driver reads a bare require as
// verify-full and refuses the certificate, and Prisma checks it only when told.
func TestMigrationAddressesSuitBothDrivers(t *testing.T) {
	open := migrationToolsFor(openView(false))
	if !strings.Contains(open.Env, "?sslmode=require&uselibpqcompat=true\"") || strings.Contains(open.PrismaConfig, "sslaccept") {
		t.Errorf("%q %q", open.Env, open.PrismaConfig)
	}
	strict := migrationToolsFor(openView(true)).PrismaConfig
	for _, want := range []string{
		`const verify = "&sslaccept=strict&sslcert=proj-a1-ca.crt";`,
		`url: process.env["DATABASE_URL"] + verify,`,
		`shadowDatabaseUrl: process.env["SHADOW_DATABASE_URL"] + verify,`,
	} {
		if !strings.Contains(strict, want) {
			t.Errorf("config %q lacks %q", strict, want)
		}
	}
}

func TestNoMigrationLinesWithoutAPostgresAddress(t *testing.T) {
	for name, change := range map[string]func(*service.DBEndpointView){
		"public off":    func(v *service.DBEndpointView) { v.Enabled = false },
		"not answering": func(v *service.DBEndpointView) { v.Available = false },
		"no port":       func(v *service.DBEndpointView) { v.Port = 0 },
		"mysql":         func(v *service.DBEndpointView) { v.Engine = "mysql" },
		"no database":   func(v *service.DBEndpointView) { v.Database = "" },
	} {
		view := openView(true)
		change(&view)
		if got := migrationToolsFor(view); got != nil {
			t.Errorf("%s: %q", name, got.Env)
		}
	}
}
