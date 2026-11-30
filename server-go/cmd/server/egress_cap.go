package main

import (
	"context"
	"log"

	"github.com/excalibase/provisioning-poc/internal/behaviour"
	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/egresscap"
	"github.com/excalibase/provisioning-poc/internal/email"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/freelimits"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// capTables is what the cap needs from the platform store.
type capTables interface {
	egresscap.Usage
	egresscap.Directory
	egresscap.Ledger
	egresscap.Reviews
}

func egressCapOn(cfg config.AppConfig) bool {
	flags := cfg.Features()
	return features.Enabled(context.Background(), flags, features.FreeLimits) && features.Enabled(context.Background(), flags, features.NetMeter)
}

// egressCapsOf is the ledger the resolver reads to throttle; nil when the store keeps none, and while
// FEATURE_NETMETER is off: with no numbers coming in, a cap recorded earlier must not keep throttling.
func egressCapsOf(cfg config.AppConfig, store any) freelimits.EgressCaps {
	if !features.Enabled(context.Background(), cfg.Features(), features.NetMeter) {
		return nil
	}
	if caps, ok := store.(freelimits.EgressCaps); ok {
		return caps
	}
	return nil
}

// egressCapEnforcer builds the monthly egress cap for the leading replica (EXC-844), or nil while
// FEATURE_FREELIMITS or FEATURE_NETMETER is off, or the store keeps no cap tables. It needs the
// meter's numbers, so it follows both flags.
func egressCapEnforcer(cfg config.AppConfig, store any, requestSweep func(), notifier egresscap.Notifier) *egresscap.Enforcer {
	if !egressCapOn(cfg) {
		return nil
	}
	tables, ok := store.(capTables)
	if !ok {
		log.Printf("egress cap: the platform store keeps no cap tables; off")
		return nil
	}
	deps := egresscap.Deps{Usage: tables, Directory: tables, Ledger: tables, Reviews: tables, Notifier: notifier, OnChange: requestSweep}
	rules := behaviour.Rules{MuteDays: cfg.Behaviour.MuteDays, GrowthFactor: cfg.Behaviour.GrowthFactor}
	return egresscap.NewEnforcer(deps, cfg.FreeLimits, rules)
}

// userFinder is the part of the platform store that reads an account.
type userFinder interface {
	FindUserByID(ctx context.Context, id string) (*domain.User, error)
}

type ownerEmails struct{ users userFinder }

func (o ownerEmails) OwnerEmail(ctx context.Context, ownerID string) (string, error) {
	user, err := o.users.FindUserByID(ctx, ownerID)
	if err != nil {
		return "", err
	}
	if user == nil {
		return "", nil // the account is gone: no address, and no point trying again
	}
	return user.Email, nil
}

// egressCapNotifier mails the owner of a capped project; nil without a mail sender, which leaves
// the throttle and the review row in place.
func egressCapNotifier(cfg config.AppConfig, mail email.Sender, users userFinder) egresscap.Notifier {
	if !email.Configured(mail) || users == nil {
		log.Printf("egress cap: no mail sender configured, owners are not emailed")
		return nil
	}
	return egresscap.NewMailNotifier(mail, ownerEmails{users: users}, egresscap.MailConfig{
		From: cfg.EmailFromAddress, FromName: cfg.EmailFromName, SupportEmail: cfg.SupportEmail,
	})
}

// wireEgressCap runs the monthly egress cap on every tick of the limit sweeper's leader (EXC-844), so the
// replica that decides a throttle is the one that applies it. Off with its flags.
func wireEgressCap(cfg config.AppConfig, sqlStore storage.PlatformStore, apps *service.AppDeployService, mail email.Sender) {
	if apps == nil || sqlStore == nil || !egressCapOn(cfg) {
		return
	}
	enforcer := egressCapEnforcer(cfg, sqlStore, func() { apps.RequestFreeLimitsSweep(context.Background()) }, egressCapNotifier(cfg, mail, sqlStore))
	if enforcer == nil {
		return
	}
	log.Printf("egress cap: on (%s)", cfg.ProvisionerMode)
	apps.SetLimitSweepHook(enforcer.Sample)
}
