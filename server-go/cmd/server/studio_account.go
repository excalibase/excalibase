package main

import (
	"context"
	"net/http"
	"time"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/email"
	"github.com/excalibase/provisioning-poc/internal/handler"
	custommw "github.com/excalibase/provisioning-poc/internal/middleware"
	"github.com/excalibase/provisioning-poc/internal/ratelimit"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/go-chi/chi/v5"
)

// Budgets for a Studio account's own password and address changes (EXC-988).
// The password checks are counted on the sign-in budgets too; these bound the
// mail a session can send and the guesses at a link.
const (
	studioAccountChangesPerHour    = 10
	studioAccountConfirmsPerMinute = 10
	studioAccountUndosPerMinute    = 10
	sdkKeyRevokeSweepInterval      = time.Minute
)

// studioAccountMount is the handler with the limits its routes are mounted behind.
type studioAccountMount struct {
	handler                *handler.StudioAccountHandler
	change, confirm, undos func(http.Handler) http.Handler
}

func newStudioAccount(cfg config.AppConfig, sqlStore storage.PlatformStore, authH *handler.AuthHandler, fresh *handler.StudioMFAHandler, mail email.Sender, counter ratelimit.Counter, sdkKeys handler.SDKKeyManager) studioAccountMount {
	fresh.SetPasswordless(sqlStore)
	h := handler.NewStudioAccountHandler(authH, fresh, sqlStore, handler.NewStudioAccountMailer(mail, cfg.StudioURL, cfg.EmailProductName))
	h.SetEmailPolicy(newSignupGuard(cfg, counter))
	// An undo of a change of address revokes the SDK keys it took there; the sweep retries a failed revoke.
	revokes := handler.NewSDKKeyRevokes(sdkKeys, sqlStore, sqlStore, sqlStore)
	h.SetSDKKeys(revokes)
	if sdkKeys != nil {
		go revokes.Run(context.Background(), sdkKeyRevokeSweepInterval)
	}
	return studioAccountMount{
		handler: h,
		change:  sharedLimit(counter, "studio-account-change", custommw.PerUser, studioAccountChangesPerHour, time.Hour),
		confirm: sharedLimit(counter, "studio-email-confirm", custommw.PerUser, studioAccountConfirmsPerMinute, time.Minute),
		undos:   sharedLimit(counter, "studio-email-revert", custommw.PerIP, studioAccountUndosPerMinute, time.Minute),
	}
}

// mountStudioAccountRoutes mounts the password and address routes under
// /api/auth. Every route but the undo link needs a signed-in session.
func mountStudioAccountRoutes(r chi.Router, d *handlerDeps) {
	body := custommw.LimitBody(custommw.AuthBodyLimit)
	r.Group(func(r chi.Router) {
		r.Use(body)
		d.studioAccount.handler.Routes(r, handler.StudioAccountLimits{
			SignedIn: []func(http.Handler) http.Handler{auth.RequireAuth, auth.RequireSessionCredential, d.rlAuthed},
			Change:   d.studioAccount.change,
			Confirm:  d.studioAccount.confirm,
			Undo:     d.studioAccount.undos,
		})
	})
}
