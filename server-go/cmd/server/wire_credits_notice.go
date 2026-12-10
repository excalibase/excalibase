package main

import (
	"context"
	"log"
	"time"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/creditnotice"
	"github.com/excalibase/provisioning-poc/internal/email"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage"
	pgstore "github.com/excalibase/provisioning-poc/internal/storage/postgres"
)

const (
	creditNoticeLockID   int64 = 0x6372_6564_6e6f_0866
	creditNoticeInterval       = time.Minute
)

// creditNoticeMail is what the credit mails say about who sends them and where to write.
func creditNoticeMail(cfg config.AppConfig) creditnotice.MailConfig {
	return creditnotice.MailConfig{From: cfg.EmailFromAddress, FromName: cfg.EmailFromName, SupportEmail: cfg.SupportEmail, StudioURL: cfg.StudioURL}
}

// creditBillingStart is when usage billing begins; the zero time means no date is announced.
func creditBillingStart(cfg config.AppConfig) time.Time { return cfg.Credits.BillingStartsAt }

// startCreditNotice mails an org's owners and admins about the $0 rules (EXC-866 C.6): the date services
// will pause, a reminder a day before, that they were paused and that they run again. It is its own
// loop on the leading replica and only reads what the enforcer writes, so a mail that cannot be sent
// never blocks or delays a pause. It runs while credit is metered, like the rules it announces.
func startCreditNotice(cfg config.AppConfig, sqlStore storage.PlatformStore, mail email.Sender) func() {
	pg, ok := sqlStore.(*pgstore.Store)
	if !creditBurnOn(cfg) || !ok {
		return func() {
			// nothing is metered here: no credit to run out, nobody to warn
		}
	}
	if !email.Configured(mail) {
		log.Printf("WARN: credit notice: no mail sender is configured, so owners are NOT warned before services pause for credit")
		return func() {
			// without a sender every mail would fail; the pause rules still run
		}
	}
	zero := pgstore.NewCreditZeroStore(pg).WithTransitionAge(creditTransitionAge(cfg))
	notifier := creditnotice.New(zero, pgstore.NewCreditNoticeStore(pg).WithPolicyAudience(policiesDecide(cfg)), mail, creditZeroAllowance(cfg), creditGrace(cfg), creditNoticeMail(cfg))
	lock := leaderLock(sqlStore, creditNoticeLockID)
	log.Printf("credit notice: owners and admins are mailed about the $0 rules, checked every %s", creditNoticeInterval)
	return notifier.Start(context.Background(), service.NewLeadership(lock), creditNoticeInterval)
}

// announcedBillingStart is the billing start date as Studio's notice shows it: empty once it is
// not in the future, or when none is set.
func announcedBillingStart(cfg config.AppConfig, now time.Time) string {
	start := creditBillingStart(cfg)
	if start.IsZero() || !start.After(now) {
		return ""
	}
	return start.UTC().Format(time.RFC3339)
}
