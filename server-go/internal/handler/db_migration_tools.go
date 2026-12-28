package handler

import (
	"fmt"
	"net/url"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/pgroles"
	"github.com/excalibase/provisioning-poc/internal/service"
)

// migrationTools is what a customer copies to run Prisma or Drizzle against
// the project from their own machine (EXC-1371). Studio and MCP print it as it
// is sent, so the three say the same.
type migrationTools struct {
	Env           string   `json:"env"`
	PrismaConfig  string   `json:"prismaConfig"`
	DrizzleConfig string   `json:"drizzleConfig"`
	Warnings      []string `json:"warnings"`
	Baseline      string   `json:"baseline"`
	// NeedsCA is set when the addresses name the certificate file to download.
	NeedsCA bool `json:"needsCa"`
}

const prismaConfigText = `// prisma.config.ts (Prisma 7)
import "dotenv/config";
import { defineConfig } from "prisma/config";
%s
export default defineConfig({
  schema: "prisma/schema.prisma",
  migrations: { path: "prisma/migrations" },
  datasource: {
    url: process.env["DATABASE_URL"]%s,
    shadowDatabaseUrl: process.env["SHADOW_DATABASE_URL"]%s,
  },
});
`

// prismaConfig names the certificate to Prisma too: it checks none unless told
// to accept strictly, and reads it from sslcert.
func prismaConfig(projectID string, verify bool) string {
	if !verify {
		return fmt.Sprintf(prismaConfigText, "", "", "")
	}
	constant := fmt.Sprintf("\nconst verify = %q;\n", "&sslaccept=strict&sslcert="+caFileName(projectID))
	return fmt.Sprintf(prismaConfigText, constant, " + verify", " + verify")
}

const drizzleConfigText = `// drizzle.config.ts
import "dotenv/config";
import { defineConfig } from "drizzle-kit";

export default defineConfig({
  dialect: "postgresql",
  schema: "./src/schema.ts",
  out: "./drizzle",
  dbCredentials: { url: process.env.DATABASE_URL! },
});
`

// passwordInAddress is what Studio says under its other connection strings.
const passwordInAddress = "Put your password in place of <password>. A generated one goes in as it is. In one you " +
	"chose, write every character that is not a letter or a digit as its percent code: % is %25, / is %2F, " +
	"# is %23, ? is %3F, @ is %40, : is %3A, a space is %20."

var migrationWarnings = []string{
	passwordInAddress,
	"Prisma empties the database in SHADOW_DATABASE_URL whenever it runs. Keep nothing there.",
	"A table made in Studio is not in your migration files. prisma migrate dev then asks to reset your database " +
		`("All data will be lost") and prisma migrate deploy stops with P3005. Answer no, and take the table into ` +
		"your migrations first with the commands below.",
	"Commit prisma/schema.prisma before those commands: prisma db pull removes the models you have not migrated " +
		"yet. Put them back from that commit afterwards. The commands are for bash or zsh.",
	"Your login can connect to the database in SHADOW_DATABASE_URL, and so can the app login (excalibase_runtime).",
}

const baselineText = `npx prisma db pull
name=$(date -u +%Y%m%d%H%M%S)_from_database
mkdir -p prisma/migrations
if [ -f prisma/migrations/migration_lock.toml ]; then from=--from-migrations=prisma/migrations; else from=--from-empty; fi
npx prisma migrate diff "$from" --to-schema prisma/schema.prisma --script > from_database.sql
mkdir prisma/migrations/$name && mv from_database.sql prisma/migrations/$name/migration.sql
printf 'provider = "postgresql"\n' > prisma/migrations/migration_lock.toml
npx prisma migrate resolve --applied $name
`

// caFileName is the name Studio's certificate download has.
func caFileName(projectID string) string { return fmt.Sprintf("%s-ca.crt", projectID) }

// migrationToolsFor is nil unless the database is a Postgres one a machine
// outside the platform can reach now.
func migrationToolsFor(view service.DBEndpointView) *migrationTools {
	if view.Engine != "" || view.Database == "" || !view.Enabled || !view.Available || view.Port <= 0 {
		return nil
	}
	needsCA := view.RequireTLS && !view.SingleHost
	line := func(name, database string) string {
		return fmt.Sprintf("%s=%q\n", name, migrationURL(view, database, needsCA))
	}
	return &migrationTools{
		Env:           line("DATABASE_URL", view.Database) + line("SHADOW_DATABASE_URL", pgroles.HelperDatabaseName(view.Database)),
		PrismaConfig:  prismaConfig(view.ProjectID, needsCA),
		DrizzleConfig: drizzleConfigText,
		Warnings:      migrationWarnings,
		Baseline:      baselineText,
		NeedsCA:       needsCA,
	}
}

// migrationURL is a database's address with the placeholder where the password
// goes.
func migrationURL(view service.DBEndpointView, database string, verify bool) string {
	// uselibpqcompat: node-postgres otherwise reads require as verify-full.
	query := "sslmode=" + domain.SSLModeRequire + "&uselibpqcompat=true"
	switch {
	case view.SingleHost:
		query = "sslmode=" + domain.SSLModeDisable
	case verify:
		query = "sslmode=" + domain.SSLModeVerifyFull + "&sslrootcert=" + caFileName(view.ProjectID)
	}
	return fmt.Sprintf("postgresql://%s:<password>@%s:%d/%s?%s",
		url.PathEscape(view.Username), view.Host, view.Port, database, query)
}
