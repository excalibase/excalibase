package main

import (
	"context"
	"log"

	"github.com/excalibase/provisioning-poc/internal/adminaccess"
	"github.com/excalibase/provisioning-poc/internal/adminconsole"
	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/email"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/handler"
	custommw "github.com/excalibase/provisioning-poc/internal/middleware"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/excalibase/provisioning-poc/internal/storage/postgres"
)

// buildAdminConsole serves the platform admin console. Running state comes
// from the same app runtime the deploy service uses, and a suspension stops
// apps through the app lifecycle, never by reaching around it.
func buildAdminConsole(cfg config.AppConfig, sqlStore storage.PlatformStore, runtime service.AppRuntime, apps *service.AppDeployService, mail email.Sender, backups service.BackupStorageSource) (*handler.AdminConsoleHandler, *adminconsole.SuspensionService) {
	queries := postgres.NewAdminConsole(sqlStore.DB()).WithNetSamples(netMeterRunning)
	console := adminconsole.NewConsole(queries, apphost.NewPostgresAppStore(sqlStore.DB()), runtime)
	console.SetAudit(sqlStore)
	console.SetCreditBalances(creditBalancesWhenOn(cfg.Features(), queries.CreditBalances))
	console.SetPlanBudgets(planBudgetsWhenOn(sqlStore))
	suspensions := adminconsole.NewSuspensionService(queries, apps, sqlStore)
	suspensions.SetHistory(queries)
	suspensions.SetNotStarted(notStartedNotice(cfg, sqlStore, mail))
	suspensions.SetNotifier(suspensionNotifier(cfg, mail, backups), func(ctx context.Context) bool {
		return features.Enabled(ctx, cfg.Features(), features.SuspensionEmails)
	})
	return handler.NewAdminConsoleHandler(console, suspensions), suspensions
}

// adminGate is the admin host's fence. Access assertions are checked only when
// the team and AUD are both configured, and the source allow-list only when
// ADMIN_ALLOW_CIDRS is set; a test may supply its own checker.
func adminGate(cfg config.AppConfig, d *handlerDeps) adminaccess.GateConfig {
	if d.adminGateOverride != nil {
		return *d.adminGateOverride
	}
	gate := adminaccess.GateConfig{AdminHost: cfg.AdminHost, Disabled: cfg.AdminConsoleDisabled(), AllowCIDRs: cfg.AdminAllowCIDRs, IsInternal: custommw.IsInternalListener}
	switch {
	case d.adminAssertions != nil:
		gate.Verifier = d.adminAssertions
	case cfg.AdminAccessEnabled():
		gate.Verifier = adminaccess.NewVerifier(adminaccess.Config{TeamDomain: cfg.AdminAccessTeamDomain, Audience: cfg.AdminAccessAud})
	}
	return gate
}

// suspensionNotifier mails the suspended account holder through the platform's
// mail sender. Without one the suspension still stands and the flag does nothing.
func suspensionNotifier(cfg config.AppConfig, mail email.Sender, backups service.BackupStorageSource) adminconsole.SuspensionNotifier {
	if !email.Configured(mail) {
		log.Printf("suspension mail: no mail sender configured, suspended account holders are not emailed")
		return nil
	}
	return service.NewSuspensionMail(mail, service.SuspensionMailConfig{
		From: cfg.EmailFromAddress, FromName: cfg.EmailFromName, SupportEmail: cfg.SupportEmail, PolicyURL: cfg.AcceptableUseURL,
		BackupsKept: func() bool {
			if backups == nil {
				return false
			}
			_, configured := backups.BackupStorage()
			return configured
		},
	})
}

// creditBalancesWhenOn answers the orgs table's balance column only while credits are on.
func creditBalancesWhenOn(flags features.Flags, read adminconsole.CreditBalances) adminconsole.CreditBalances {
	return func(ctx context.Context, orgIDs []string) (map[string]int64, error) {
		if !features.Enabled(ctx, flags, features.Credits) {
			return nil, nil
		}
		return read(ctx, orgIDs)
	}
}

// planBudgetsWhenOn answers the orgs table's budget column from the store's budget report;
// the report is empty while the budget is off, so the column is then too.
func planBudgetsWhenOn(sqlStore storage.PlatformStore) adminconsole.PlanBudgets {
	source, ok := sqlStore.(handler.PlanBudgetSource)
	if !ok {
		return nil
	}
	return func(ctx context.Context, orgIDs []string) (map[string]adminconsole.OrgBudget, error) {
		budgets := make(map[string]adminconsole.OrgBudget, len(orgIDs))
		for _, orgID := range orgIDs {
			report, err := source.PlanBudgetReport(ctx, orgID)
			if err != nil {
				return nil, err
			}
			if !report.Enabled {
				return nil, nil
			}
			budgets[orgID] = adminconsole.OrgBudget{
				CPUMilliUsed: report.Used.CPUMilli, CPUMilliLimit: report.Budget.CPUMilli,
				MemoryBytesUsed: report.Used.MemoryBytes, MemoryBytesLimit: report.Budget.MemoryBytes,
			}
		}
		return budgets, nil
	}
}
