package main

import (
	"context"
	"log"
	"os"
	"sync"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/handler"
	custommw "github.com/excalibase/provisioning-poc/internal/middleware"
	"github.com/excalibase/provisioning-poc/internal/ratelimit"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/sshkeys"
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

// sshBastionParts is the bastion's handler and the service behind it, whose
// counted refusals a background loop writes.
type sshBastionParts struct {
	handler  *handler.SSHBastionHandler
	keys     *handler.SSHBastionKeysHandler
	denyList *handler.SSHBastionDenyListHandler
	service  *sshtunnel.Service
}

// newSSHBastion answers the SSH bastion (EXC-966) from the platform database:
// each open decided from live state, its session row written before the
// answer. A store that cannot hold switches, allow-lists or bans leaves it
// unwired, so no tunnel opens.
func newSSHBastion(cfg config.AppConfig, sqlStore storage.PlatformStore, instances storage.InstanceStore, counter ratelimit.Counter) sshBastionParts {
	stores, ok := sqlStore.(sshBastionStores)
	if !ok || counter == nil {
		return sshBastionParts{}
	}
	facts := sshtunnel.NewPostgresFacts(stores.DB(), instances, stores, stores, stores)
	// IAM: the authorizer still decides by the stored org role (membership.Grants);
	// once policies decide, it needs the policy source here.
	authorizer, err := service.NewSSHAuthorizer(facts, sshtunnel.NewBanList(stores), cfg.DBEndpointDomain)
	if err != nil {
		log.Printf("ERROR: ssh bastion: %v", err)
		return sshBastionParts{}
	}
	edge := sshtunnel.NewPostgresEdgeStore(stores.DB())
	guard, err := newSSHEdgeGuard(edge)
	if err != nil {
		log.Printf("ERROR: ssh bastion: %v", err)
		return sshBastionParts{}
	}
	svc, err := sshtunnel.NewService(authorizer, facts, counter, sshtunnel.NewPostgresStore(stores.DB()), guard, sshtunnel.DefaultConfig())
	if err != nil {
		log.Printf("ERROR: ssh bastion: %v", err)
		return sshBastionParts{}
	}
	keys := handler.NewSSHBastionKeysHandler(sshkeys.NewPostgresStore(stores.DB(), domain.DefaultSSHKeyLimits()))
	return sshBastionParts{handler: handler.NewSSHBastionHandler(svc), keys: keys,
		denyList: handler.NewSSHBastionDenyListHandler(edge), service: svc}
}

// newSSHEdgeGuard bans source addresses from the bastion's port after failed
// logins, sparing SSH_BASTION_NEVER_BAN; a list it cannot read leaves the
// bastion unwired rather than banning without it.
func newSSHEdgeGuard(edge sshtunnel.EdgeStore) (*sshtunnel.EdgeGuard, error) {
	rules, err := config.SSHBastionEdgeBanRules(os.Getenv)
	if err != nil {
		return nil, err
	}
	return sshtunnel.NewEdgeGuard(edge, rules)
}

// mountSSHBastionRoutes serves the bastion's calls while sshbastion is on, to
// its service token alone and on the in-cluster listener only, so a leaked
// token is no use from the internet; off, they do not exist.
func mountSSHBastionRoutes(r chi.Router, d *handlerDeps) {
	if d.sshBastion.handler == nil {
		return
	}
	r.Group(func(r chi.Router) {
		r.Use(features.Require(d.features, features.SSHBastion))
		r.Use(custommw.RequireInternalListener)
		d.sshBastion.handler.Routes(r)
		if d.sshBastion.keys != nil {
			d.sshBastion.keys.Routes(r)
		}
		if d.sshBastion.denyList != nil {
			d.sshBastion.denyList.Routes(r)
		}
	})
}

// startSSHTunnelSweeper writes the bastion service's counted refusals
// whenever it is wired, and, while the feature is on, keeps the session and
// auth event tables to their retention and closes sessions whose close report
// was lost. The returned stop writes what is still counted before it returns.
func startSSHTunnelSweeper(cfg config.AppConfig, sqlStore storage.PlatformStore, bastion *sshtunnel.Service) func() {
	ctx, cancel := context.WithCancel(context.Background())
	var running sync.WaitGroup
	if bastion != nil {
		running.Go(func() { bastion.RunRefusalFlush(ctx, sshtunnel.DefaultRefusalFlushInterval) })
	}
	if sqlStore != nil && cfg.Features().Enabled(context.Background(), features.SSHBastion) {
		sweeper := sshtunnel.NewSweeper(sshtunnel.NewPostgresStore(sqlStore.DB()), sshtunnel.DefaultSweepInterval, sshtunnel.DefaultRetention())
		go sweeper.Run(ctx)
	}
	return func() {
		cancel()
		running.Wait()
	}
}
