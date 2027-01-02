package main

import (
	"context"
	"fmt"
	"log"
	"time"

	"github.com/excalibase/provisioning-poc/internal/accountdelete"
	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/emailhash"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage"
	pgstore "github.com/excalibase/provisioning-poc/internal/storage/postgres"
)

// The address of an account asked to be deleted stays readable until accountdelete.HashAddressAfter from the request
// (Vietnam Decree 356 Art 5), then a leader-only sweep hashes it everywhere the platform kept it, the account gone or not (EXC-1111d, EXC-1139).
const (
	emailRetentionLockID   int64 = 0x6572_6574_656d_0c01
	emailRetentionInterval       = time.Hour
	emailRetentionBatch          = 200
	// emailRetentionMaxBatches bounds one tick, so a backlog is worked off over several ticks.
	emailRetentionMaxBatches = 25
	// emailHashKeyMetric keys the platform alert raised while the sweep cannot run for want of its key.
	emailHashKeyMetric = "platform.account-email-hash-key"
	// emailsWaitMetric keys the one raised while an address that is due waits for the staff's yes.
	emailsWaitMetric = "platform.account-emails-wait"
	// emailAlertIDFormat makes an alert's id of its metric and the moment it is raised.
	emailAlertIDFormat = "%s-%d"
)

// emailRetentionWork is what the sweep needs of the platform store.
type emailRetentionWork interface {
	SweepDeletedAccountEmails(ctx context.Context, cutoff time.Time, limit int) (pgstore.EmailRetentionReport, error)
	FirstDeletedAccountDue(ctx context.Context, cutoff time.Time) (requestedAt time.Time, found bool, err error)
	PurgeStaleEmailVerifications(ctx context.Context, cutoff time.Time, limit int) (int64, error)
}

var _ emailRetentionWork = (*pgstore.Store)(nil)

// emailRetentionAlerts raises and resolves the alerts of this sweep; both parts may be nil in a build with no alerting.
type emailRetentionAlerts struct {
	alerts   *service.AlertingService
	notifier service.AlertNotifier
}

func (a emailRetentionAlerts) keyMissing(ctx context.Context, missing bool) {
	a.track(ctx, emailHashKeyMetric, missing, "ACCOUNT_EMAIL_HASH_KEY is not set: the addresses of accounts asked to be deleted more than 9 days ago are not being made unreadable. "+
		"Set the key (openssl rand -hex 32) and keep it with the other platform secrets; losing it later lets a deleted address earn a second sign-up credit")
}

// addressWaits tells staff by when the first of the waiting addresses has to be unreadable.
func (a emailRetentionAlerts) addressWaits(ctx context.Context, waits bool, by time.Time) {
	a.track(ctx, emailsWaitMetric, waits, fmt.Sprintf("The addresses of deleted accounts wait, because nothing is removed until staff have looked at the queue and let it go on. "+
		"The first of them has to be unreadable by %s; every hour after that is too late. Look at the queue now", by.UTC().Format(time.RFC3339)))
}

func (a emailRetentionAlerts) track(ctx context.Context, metric string, breached bool, message string) {
	if a.alerts == nil {
		return
	}
	change := a.alerts.Track("", metric, breached, func() domain.Alert {
		now := time.Now()
		return domain.Alert{ID: fmt.Sprintf(emailAlertIDFormat, metric, now.UnixNano()), Severity: "CRITICAL", Message: message, Timestamp: &domain.FlexTime{Time: now}}
	})
	if a.notifier != nil && (change.Raised != nil || change.Resolved != nil) {
		a.notifier.Notify(ctx, change)
	}
}

// emailRetentionPass is one tick on the leading replica.
type emailRetentionPass struct {
	work   emailRetentionWork
	keyed  bool
	alerts emailRetentionAlerts
	now    func() time.Time
	refuse func(context.Context) error // asked before an address is changed (service.RefuseRemoving)
}

func (p emailRetentionPass) run(ctx context.Context) {
	if !p.keyed {
		// Never skipped silently: one line and one alert per tick for as long as the key is missing.
		log.Printf("ERROR account email retention: %v; nothing was hashed this tick", emailhash.ErrKeyMissing)
		p.alerts.keyMissing(ctx, true)
		return
	}
	p.alerts.keyMissing(ctx, false)
	cutoff := p.now().Add(-accountdelete.HashAddressAfter)
	accounts, waiting := p.sweepAccounts(ctx, cutoff)
	// A link that expired before cutoff is of no use to anybody, whatever became of its account: this does not ask.
	links, err := p.work.PurgeStaleEmailVerifications(ctx, cutoff, emailRetentionBatch)
	if err != nil {
		log.Printf("ERROR account email retention: stale mailed links: %v", err)
	}
	if accounts > 0 || waiting > 0 || links > 0 {
		log.Printf("account email retention: accounts=%d waiting=%d staleMailedLinks=%d", accounts, waiting, links)
	}
}

// sweepAccounts does every address that is due by cutoff, also those that had to wait: what counts is the day of the request.
func (p emailRetentionPass) sweepAccounts(ctx context.Context, cutoff time.Time) (accounts, waiting int) {
	if p.refuse(ctx) != nil {
		first, found, err := p.work.FirstDeletedAccountDue(ctx, cutoff)
		if err != nil {
			log.Printf("ERROR account email retention: which address is due first: %v", err)
			return 0, 0
		}
		p.alerts.addressWaits(ctx, found, first.Add(accountdelete.HashAddressAfter))
		return 0, 0
	}
	for range emailRetentionMaxBatches {
		report, err := p.work.SweepDeletedAccountEmails(ctx, cutoff, emailRetentionBatch)
		accounts, waiting = accounts+report.Accounts, waiting+report.Waiting
		if err != nil {
			log.Printf("ERROR account email retention: %v (accounts done this tick: %d)", err, accounts)
			return accounts, waiting
		}
		if report.Accounts+report.Waiting < emailRetentionBatch {
			break
		}
	}
	p.alerts.addressWaits(ctx, false, time.Time{})
	return accounts, waiting
}

// wireEmailRetention gives the platform store its key and starts the leader-only sweep. It returns the stop function.
func wireEmailRetention(cfg config.AppConfig, sqlStore storage.PlatformStore, alerts *service.AlertingService, notifier service.AlertNotifier, refuse func(context.Context) error) func() {
	work, ok := sqlStore.(emailRetentionWork)
	if !ok {
		return func() {
			// Nothing was started: a store with no retention work has nothing to stop.
		}
	}
	pass := emailRetentionPass{work: work, alerts: emailRetentionAlerts{alerts: alerts, notifier: notifier}, now: time.Now, refuse: refuse}
	hasher, err := emailhash.New(config.AccountEmailHashKey())
	if err != nil {
		log.Printf("WARN account email retention: %v", err)
	} else if setter, ok := sqlStore.(interface{ SetEmailHasher(*emailhash.Hasher) }); ok {
		setter.SetEmailHasher(hasher)
		pass.keyed = true
	}
	leadership := service.NewLeadership(leaderLock(sqlStore, emailRetentionLockID))
	loopCtx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		leadTicks(loopCtx, leadership, emailRetentionInterval, pass.run)
	}()
	return func() {
		cancel()
		<-done
		if err := leadership.Close(context.Background()); err != nil {
			log.Printf("WARN: account email retention: release leadership: %v", err)
		}
	}
}

// leadTicks runs pass at once and then every interval, on the replica that leads, until ctx ends.
func leadTicks(ctx context.Context, leadership *service.Leadership, interval time.Duration, pass func(context.Context)) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		leader, err := leadership.IsLeader(ctx)
		switch {
		case err != nil:
			log.Printf("WARN account email retention: leadership unknown: %v", err)
		case leader:
			pass(ctx)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}
