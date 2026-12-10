package main

import (
	"context"
	"log"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/email"
	"github.com/excalibase/provisioning-poc/internal/planbudget"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage"
	pgstore "github.com/excalibase/provisioning-poc/internal/storage/postgres"
)

// creditAudience adapts the credit notice's address lookup (verified owners and admins) to the over-budget mail.
type creditAudience struct{ store *pgstore.CreditNoticeStore }

func (a creditAudience) OrgAudience(ctx context.Context, orgID string) (string, []string, error) {
	audience, err := a.store.Audience(ctx, orgID)
	return audience.OrgName, audience.Recipients, err
}

// overBudgetHook is the refusal hook that mails an org when the plan budget stops a step; nil
// without a mail sender, where the stop still stands.
func overBudgetHook(cfg config.AppConfig, audience service.OverBudgetAudience, throttle service.OverBudgetThrottle, mail email.Sender) planbudget.RefusalHook {
	if !email.Configured(mail) {
		log.Printf("WARN: over-budget mail: no mail sender is configured, so orgs are NOT told when their plan budget stops a step")
		return nil
	}
	return service.NewOverBudgetMail(mail, audience, throttle, service.OverBudgetMailConfig{
		From: cfg.EmailFromAddress, FromName: cfg.EmailFromName, SupportEmail: cfg.SupportEmail, StudioURL: cfg.StudioURL,
	}).Refused
}

// wireOverBudgetMail tells an org by mail when the plan budget stops a step. It applies only while
// the budget does (the gate is inactive otherwise).
func wireOverBudgetMail(cfg config.AppConfig, sqlStore storage.PlatformStore, gate *planbudget.Gate, mail email.Sender) {
	pg, ok := sqlStore.(*pgstore.Store)
	if !ok || gate == nil {
		return
	}
	if hook := overBudgetHook(cfg, creditAudience{store: pgstore.NewCreditNoticeStore(pg).WithPolicyAudience(policiesDecide(cfg))}, pgstore.NewOverBudgetMailStore(pg), mail); hook != nil {
		gate.SetRefusalHook(hook)
	}
}
