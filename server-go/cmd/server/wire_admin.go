package main

import (
	"context"
	"log"
	"time"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/email"
	"github.com/excalibase/provisioning-poc/internal/handler"
	custommw "github.com/excalibase/provisioning-poc/internal/middleware"
	"github.com/excalibase/provisioning-poc/internal/orgguard"
	"github.com/excalibase/provisioning-poc/internal/permissions"
	"github.com/excalibase/provisioning-poc/internal/ratelimit"
	"github.com/excalibase/provisioning-poc/internal/schema"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// newPermissionHandler serves API permissions; tracking a function reads its
// live definition from the project database.
func newPermissionHandler(cfg config.AppConfig, sqlStore storage.PlatformStore, projects handler.ProjectFinder,
	projectDB permissions.ProjectPools) *handler.PermissionHandler {
	live := permissions.NewProjectDatabase(projectDB,
		schema.NewIntrospector().WithStatementTimeout(cfg.ProjectDBStatementTimeout))
	return handler.NewPermissionHandler(sqlStore.Permissions(), projects, live)
}

// newAIActivityHandler serves the MCP activity feed; revoking from it needs
// the platform Postgres store.
func newAIActivityHandler(sqlStore storage.PlatformStore) *handler.AIActivityHandler {
	h := handler.NewAIActivityHandler(sqlStore, sqlStore)
	if revokes, ok := sqlStore.(handler.ActivityRevokeStore); ok {
		h.SetRevokeStore(revokes)
	} else {
		log.Println("WARN: no Postgres platform store — tokens cannot be revoked from the AI activity feed")
	}
	return h
}

// buildHandlerDeps constructs every HTTP handler the router needs.
// newOrgHandler builds the org handler and wires the instance store so the
// project-member endpoints can verify a project belongs to the URL's org
// before operating on it (prevents cross-org project-member enumeration).
func newOrgHandler(replicas int, sqlStore storage.PlatformStore, instances storage.InstanceStore, nodes handler.NodePlacement, planChanged func()) *handler.OrgHandler {
	h := handler.NewOrgHandler(sqlStore, sqlStore)
	configureOrgHandler(h, instances, newOrgGuard(replicas, instances, sqlStore), nodes, planChanged)
	h.SetAudit(sqlStore)
	return h
}

// orgInviteMailsPerHour caps the invitation mails one member can trigger.
const orgInviteMailsPerHour = 20

// withInviteMail makes the org handler mail each invite and caps how many one member sends.
func withInviteMail(h *handler.OrgHandler, cfg config.AppConfig, mail email.Sender, counter ratelimit.Counter) *handler.OrgHandler {
	h.SetInviteMailer(handler.NewOrgInviteMailer(mail, cfg.StudioURL, cfg.EmailProductName),
		sharedLimit(counter, "org-invite-mail", custommw.PerUser, orgInviteMailsPerHour, time.Hour))
	return h
}

// configureOrgHandler is the wiring every org handler gets, shared with the
// router tests so they run the production setup rather than their own.
func configureOrgHandler(h *handler.OrgHandler, instances storage.InstanceStore, guard *orgguard.Guard, nodes handler.NodePlacement, planChanged func()) {
	h.SetInstanceStore(instances)
	h.SetOrgGuard(guard)
	h.SetNodePlacement(nodes)
	h.SetPlanChangeHook(planChanged)
}

// newAlertHandler wires the stores the platform-wide alert reads scope their
// results with; without them the handler refuses rather than answer unscoped.
func newAlertHandler(svc *service.AlertingService, instances storage.InstanceStore, orgs storage.OrgStore) *handler.AlertHandler {
	h := handler.NewAlertHandler(svc)
	h.SetScope(instances, orgs)
	h.SetDatabaseHomes(databaseHomesOf(orgs))
	return h
}

// databaseHomesOf is the platform store's read of where each database lives, for the lists the policies filter. A
// store that cannot say is nil, which those lists refuse.
func databaseHomesOf(store any) handler.DatabaseHomes {
	homes, _ := store.(storage.DatabaseHomeReader)
	return homes
}

// bootstrapDefaultOrgIfNeeded creates the default org for self-hosted mode
// once at least one user exists. Cloud mode skips this — orgs are minted via
// the org API.
func bootstrapDefaultOrgIfNeeded(cfg config.AppConfig, sqlStore storage.PlatformStore) {
	if cfg.IsCloud() {
		return
	}
	all, _ := sqlStore.FindAllUsers(context.Background())
	users := domain.HumanUsers(all)
	if len(users) == 0 {
		return
	}
	if err := auth.BootstrapDefaultOrg(context.Background(), sqlStore, users[0].ID); err != nil {
		log.Fatalf("Failed to bootstrap default org: %v", err)
	}
}

// watchInfraNames reports databases without stored infra names to the admin alerts. It runs
// once the alert table is attached, so nothing found earlier lands in the file-backed list.
func watchInfraNames(sqlStore storage.PlatformStore, alerts *infraNamesAlerts) {
	if watcher, ok := sqlStore.(interface {
		ObserveInfraNames(storage.InfraNamesObserver)
	}); ok {
		watcher.ObserveInfraNames(alerts)
	}
}
