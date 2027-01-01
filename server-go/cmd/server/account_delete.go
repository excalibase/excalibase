package main

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/excalibase/provisioning-poc/internal/accountdelete"
	"github.com/excalibase/provisioning-poc/internal/adminconsole"
	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/authz"
	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/email"

	"github.com/excalibase/provisioning-poc/internal/handler"
	custommw "github.com/excalibase/provisioning-poc/internal/middleware"
	"github.com/excalibase/provisioning-poc/internal/ratelimit"
	"github.com/excalibase/provisioning-poc/internal/s3keys"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage"
	pgstore "github.com/excalibase/provisioning-poc/internal/storage/postgres"
	"github.com/excalibase/provisioning-poc/internal/vaultclient"
)

// accountDeleteTokensPerMinute is how many mailed tokens one address or account may try a minute.
const accountDeleteTokensPerMinute = 10

// accountDeleteParts are the account-deletion service (EXC-989), which the
// admin delete and the deletion sweep use whatever the flag, and the handler
// of the self-service routes, which only accountdelete mounts.
type accountDeleteParts struct {
	service *accountdelete.Service
	handler *handler.AccountDeleteHandler
	// stuckAccounts is the admin console's list of deletions that cannot finish (EXC-1127).
	stuckAccounts adminconsole.StuckAccountSource
}

// accountDeleteArgs are what the deletion reaches beyond the platform database.
type accountDeleteArgs struct {
	cfg      config.AppConfig
	sqlStore storage.PlatformStore
	store    storage.InstanceStore
	provSvc  *service.ProvisioningService
	mail     email.Sender
	mfa      *handler.StudioMFAHandler
	vault    vaultclient.VaultClient
	counter  ratelimit.Counter
	admin    *handler.AuthHandler
	// alerts is where a deletion that cannot finish raises its platform alerts; nil raises none.
	alerts *service.AlertingService
}

func newAccountDelete(a accountDeleteArgs) accountDeleteParts {
	pg := accountdelete.NewPostgresStore(a.sqlStore.DB())
	pg.SetOwnerGrant(pgstore.GrantOrgOwnerInTx)
	pg.SetMembers(a.sqlStore)
	pg.SetLease(accountDeleteLease(a.cfg.PauseTimeout))
	mailer := handler.NewAccountDeletionMailer(a.mail, a.cfg.StudioURL, a.cfg.EmailProductName)
	deps := accountdelete.Deps{Store: pg, Projects: projectLifecycle{prov: a.provSvc, store: a.store}, Notifier: mailer,
		Auditor: accountdelete.NewAuditLog(a.sqlStore), HandOver: pg}
	deps = stuckReporting(deps, pg, mailer, a.alerts, func() service.AlertNotifier { return adminAlertNotifier(a.cfg, a.sqlStore, a.mail, a.alerts) })
	if a.mfa != nil {
		deps.ForgetMFA = a.mfa.Forget
	}
	if a.vault != nil {
		deps.ForgetS3Secret = s3keys.NewVaultSecrets(a.vault).Delete
	}
	svc := accountdelete.NewService(deps)
	a.admin.SetAccountDeleter(svc)
	h := handler.NewAccountDeleteHandler(svc)
	if a.mfa != nil {
		a.mfa.SetPasswordless(a.sqlStore)
		h.SetFreshAuth(a.mfa)
	}
	h.SetUsers(a.sqlStore)
	h.SetOwnership(pg, mailer)
	h.SetAuditLog(a.sqlStore)
	h.SetTokenLimit(sharedLimit(a.counter, "account-delete-token", custommw.PerIP, accountDeleteTokensPerMinute, time.Minute))
	return accountDeleteParts{service: svc, handler: h, stuckAccounts: stuckAccountList{store: pg}}
}

// mountAccountDeleteRoutes mounts the caller's own deletion under /api/auth/account. It ends every
// credential, so only a signed-in session may ask; the cancel is public, the account being switched off.
func mountAccountDeleteRoutes(r chi.Router, d *handlerDeps) {
	h := d.accountDelete.handler
	if h == nil {
		return
	}
	r.Route("/account", func(r chi.Router) {
		r.With(d.rlUnauth, custommw.LimitBody(custommw.AuthBodyLimit)).Group(h.CancelRoute)
		r.With(auth.RequireAuth, auth.RequireSessionCredential, d.rlAuthed).Group(h.SelfRoutes)
	})
}

// mountOwnershipTransfer adds the transfer under /api/orgs. The flag goes first, so while it is off the
// route answers as never mounted, before the org's suspension guard reads anything.
func mountOwnershipTransfer(r chi.Router, d *handlerDeps) {
	h := d.accountDelete.handler
	if h == nil || d.orgHandler == nil {
		return
	}
	r.With(auth.RequireSessionCredential, d.rlAuthed, d.orgHandler.SuspendedWriteGuard(),
		d.orgHandler.RequireOrgAction(authz.OrgTransferOwnership)).
		Post("/{orgId}/transfer-ownership", h.TransferOwnership)
}

// projectLifecycle gives a project of an org being deleted the project grace period.
type projectLifecycle struct {
	prov  *service.ProvisioningService
	store storage.InstanceStore
}

func (p projectLifecycle) ScheduleProjectDeletion(ctx context.Context, projectID string) (*time.Time, error) {
	return scheduledDue(p.prov.ScheduleDeletion(ctx, projectID, service.DeprovisionOptions{}))
}

// scheduledDue is the due date a schedule set; none for a project deleted at once or not scheduled.
func scheduledDue(scheduled *domain.DatabaseInstance, err error) (*time.Time, error) {
	if scheduled == nil {
		return nil, scheduleError(err)
	}
	return scheduled.DeletionDueAt, scheduleError(err)
}

// scheduleError tells the deletion which failure may have left the project part way through its own stop.
func scheduleError(err error) error {
	if errors.Is(err, service.ErrDeletionStopFailed) {
		return fmt.Errorf("%w: %w", accountdelete.ErrProjectStopFailed, err)
	}
	return err
}

// accountDeleteLease outlasts a deletion's stop: the pause bounds each of its waits (backup, then the
// database stopping) by pauseTimeout.
func accountDeleteLease(pauseTimeout time.Duration) time.Duration {
	return max(accountdelete.DefaultLease, 4*pauseTimeout)
}

// DeleteProjectNow deletes the project at once, backups included (EXC-1111b's delete now); the answer comes when
// the project is recorded as DELETING and the teardown goes on after it.
func (p projectLifecycle) DeleteProjectNow(ctx context.Context, projectID string) error {
	_, err := p.prov.DeleteNowInBackground(ctx, projectID, service.DeprovisionOptions{})
	return err
}

func (p projectLifecycle) CancelProjectDeletion(ctx context.Context, projectID string) error {
	return planFull(p.prov.CancelAccountsDeletion(ctx, projectID))
}

func (p projectLifecycle) ReturnProjectUnprotected(ctx context.Context, projectID string) error {
	return planFull(p.prov.CancelAccountsDeletionUnprotected(ctx, projectID))
}

// planFull gives the deletion the plan's refusal without the customer's "cancel again before" date.
func planFull(err error) error {
	var full *service.RestoreProjectLimitError
	if !errors.As(err, &full) {
		return err
	}
	undated := *full
	undated.DueAt = nil
	return &accountdelete.PlanFullError{Reason: undated.Error()}
}

func (p projectLifecycle) ProjectDeletion(_ context.Context, projectID string) (scheduledAt, dueAt *time.Time, err error) {
	inst, err := p.store.FindByProjectID(projectID)
	if err != nil || inst == nil {
		return nil, nil, err
	}
	return inst.DeletionScheduledAt, inst.DeletionDueAt, nil
}

func (p projectLifecycle) ProjectStatus(_ context.Context, projectID string) (string, error) {
	inst, err := p.store.FindByProjectID(projectID)
	if err != nil || inst == nil {
		return "", err
	}
	// One without a database has no status of its own for it, and a cancel must take its deletion back too.
	if service.StopsForDeletion(inst) {
		return string(domain.StatusPausing), nil
	}
	return inst.Status, nil
}
