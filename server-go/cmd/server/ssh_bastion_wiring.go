package main

import (
	"context"
	"log"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/handler"
	"github.com/excalibase/provisioning-poc/internal/ratelimit"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/sshtunnel"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/go-chi/chi/v5"
)

// sshBastionStores is what the bastion's answers are read from.
type sshBastionStores interface {
	storage.PlatformStore
	storage.SSHTunnelSwitchStore
	storage.DBSourceAllowListStore
	storage.DBBanStore
}

// newSSHBastionHandler answers the SSH bastion (EXC-966) from the platform
// database: each open decided from live state, its session row written before
// the answer. A store that cannot hold switches, allow-lists or bans leaves it
// unwired, so no tunnel opens.
func newSSHBastionHandler(cfg config.AppConfig, sqlStore storage.PlatformStore, instances storage.InstanceStore, counter ratelimit.Counter) *handler.SSHBastionHandler {
	stores, ok := sqlStore.(sshBastionStores)
	if !ok || counter == nil {
		return nil
	}
	facts := sshtunnel.NewPostgresFacts(stores.DB(), instances, stores, stores, stores)
	// IAM: the authorizer still decides by the stored org role (membership.Grants);
	// once policies decide, it needs the policy source here.
	authorizer, err := service.NewSSHAuthorizer(facts, sshtunnel.NewBanList(stores), cfg.DBEndpointDomain)
	if err != nil {
		log.Printf("ERROR: ssh bastion: %v", err)
		return nil
	}
	svc, err := sshtunnel.NewService(authorizer, facts, counter, sshtunnel.NewPostgresStore(stores.DB()), sshtunnel.DefaultConfig())
	if err != nil {
		log.Printf("ERROR: ssh bastion: %v", err)
		return nil
	}
	return handler.NewSSHBastionHandler(svc)
}

// mountSSHBastionRoutes serves the bastion's calls while sshbastion is on, to
// its service token alone; off, they do not exist.
func mountSSHBastionRoutes(r chi.Router, d *handlerDeps) {
	if d.sshBastionHandler == nil {
		return
	}
	r.Group(func(r chi.Router) {
		r.Use(features.Require(d.features, features.SSHBastion))
		d.sshBastionHandler.Routes(r)
	})
}

// startSSHTunnelSweeper keeps the session and auth event tables to their
// retention and closes sessions whose close report was lost, while the
// feature is on.
func startSSHTunnelSweeper(cfg config.AppConfig, sqlStore storage.PlatformStore) func() {
	if sqlStore == nil || !cfg.Features().Enabled(context.Background(), features.SSHBastion) {
		return func() {
			// Nothing was started, so there is nothing to stop.
		}
	}
	sweeper := sshtunnel.NewSweeper(sshtunnel.NewPostgresStore(sqlStore.DB()), sshtunnel.DefaultSweepInterval, sshtunnel.DefaultRetention())
	ctx, cancel := context.WithCancel(context.Background())
	go sweeper.Run(ctx)
	return cancel
}
