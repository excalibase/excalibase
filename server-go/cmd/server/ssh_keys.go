package main

import (
	"context"
	"time"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/email"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/handler"
	custommw "github.com/excalibase/provisioning-poc/internal/middleware"
	"github.com/excalibase/provisioning-poc/internal/ratelimit"
	"github.com/excalibase/provisioning-poc/internal/sshkeys"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/go-chi/chi/v5"
)

// sshKeyConfirmsPerMinute is how many confirmation tokens one account may try a minute.
const sshKeyConfirmsPerMinute = 10

// newSSHKeysHandler serves the caller's own SSH keys (EXC-966). Adding one
// asks for the password again (and the second step), and add and revoke are mailed.
func newSSHKeysHandler(cfg config.AppConfig, sqlStore storage.PlatformStore, fresh *handler.StudioMFAHandler, mail email.Sender, counter ratelimit.Counter) *handler.SSHKeysHandler {
	keys := sshkeys.NewService(sshkeys.NewPostgresStore(sqlStore.DB(), domain.DefaultSSHKeyLimits()))
	h := handler.NewSSHKeysHandler(keys)
	h.SetAuditLog(sqlStore)
	if fresh != nil {
		fresh.SetPasswordless(sqlStore)
		h.SetFreshAuth(fresh)
	}
	h.SetNotifier(handler.NewSSHKeyMailer(mail, cfg.StudioURL, cfg.EmailProductName))
	h.SetConfirmLimit(sharedLimit(counter, "ssh-key-confirm", custommw.PerUser, sshKeyConfirmsPerMinute, time.Minute))
	return h
}

// mountSSHKeyRoutes mounts the caller's key routes under /api/auth. A key is a
// credential the account holder manages by hand, so only a signed-in session may.
func mountSSHKeyRoutes(r chi.Router, d *handlerDeps) {
	r.With(features.Require(d.features, features.SSHBastion), auth.RequireAuth, auth.RequireSessionCredential, d.rlAuthed).
		Route("/ssh-keys", d.sshKeysHandler.Routes)
}

// sshKeySweeperFor returns the sweep that revokes deleted accounts' keys and
// mails expiry reminders, or nil while the feature is off or unavailable.
// Without a mail sender it claims no reminders, so none is lost unsent.
func sshKeySweeperFor(cfg config.AppConfig, store sshkeys.Store, mail email.Sender) *sshkeys.Sweeper {
	if !cfg.Features().Enabled(context.Background(), features.SSHBastion) {
		return nil
	}
	sweeper := sshkeys.NewSweeper(store, sshkeys.DefaultSweepInterval)
	if email.Configured(mail) {
		sweeper.SetExpiryNotifier(handler.NewSSHKeyMailer(mail, cfg.StudioURL, cfg.EmailProductName))
	}
	return sweeper
}

// startSSHKeySweeper runs that sweep until the returned stop is called.
func startSSHKeySweeper(cfg config.AppConfig, sqlStore storage.PlatformStore, mail email.Sender) func() {
	sweeper := sshKeySweeperFor(cfg, sshkeys.NewPostgresStore(sqlStore.DB(), domain.DefaultSSHKeyLimits()), mail)
	if sweeper == nil {
		return func() {
			// Nothing was started, so there is nothing to stop.
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	go sweeper.Run(ctx)
	return cancel
}
