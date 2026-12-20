package main

import (
	"context"
	"log"
	"os"
	"sync"
	"time"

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
	events   *sshtunnel.Events
	closures *sshtunnel.PostgresStore
	// access is what Studio is told about connecting; it needs no wired bastion.
	access handler.SSHAccessSource
}

const (
	// sshEventsRequery is how often a waiting long-poll reads the closure log again without a notification.
	sshEventsRequery = time.Second
	// sshEventsMaxWait is the longest the long-poll is held; shorter than any proxy's idle timeout.
	sshEventsMaxWait = 25 * time.Second
)

// listenerConnections is the platform-database connections the SSH tunnel
// listener holds on top of the pools: one while sshbastion is on.
func listenerConnections(cfg config.AppConfig) int {
	if cfg.Features().Enabled(context.Background(), features.SSHBastion) {
		return sshtunnel.ListenConnections
	}
	return 0
}

// newSSHBastion answers the SSH bastion (EXC-966) from the platform database:
// each open decided from live state, its session row written before the
// answer. A store that cannot hold switches, allow-lists or bans leaves it
// unwired, so no tunnel opens.
func newSSHBastion(cfg config.AppConfig, sqlStore storage.PlatformStore, instances storage.InstanceStore, counter ratelimit.Counter, policy service.SSHPolicy) sshBastionParts {
	stores, ok := sqlStore.(sshBastionStores)
	if !ok || counter == nil || policy == nil {
		return sshBastionParts{}
	}
	facts := sshtunnel.NewPostgresFacts(stores.DB(), instances, stores, stores, stores)
	authorizer, err := service.NewSSHAuthorizer(facts, sshtunnel.NewBanList(stores), cfg.DBEndpointDomain)
	if err != nil {
		log.Printf("ERROR: ssh bastion: %v", err)
		return sshBastionParts{}
	}
	// A tunnel opens by the person's policies; without them every open would be refused.
	authorizer.WithPolicy(policy)
	store := sshtunnel.NewPostgresStore(stores.DB())
	edge := sshtunnel.NewPostgresEdgeStore(stores.DB())
	guard, err := newSSHEdgeGuard(edge)
	if err != nil {
		log.Printf("ERROR: ssh bastion: %v", err)
		return sshBastionParts{}
	}
	svc, err := sshtunnel.NewService(authorizer, facts, counter, store, guard, sshtunnel.DefaultConfig())
	if err != nil {
		log.Printf("ERROR: ssh bastion: %v", err)
		return sshBastionParts{}
	}
	events := sshtunnel.NewEvents(store, sshEventsRequery)
	keys := handler.NewSSHBastionKeysHandler(sshkeys.NewPostgresStore(stores.DB(), domain.DefaultSSHKeyLimits()))
	return sshBastionParts{handler: handler.NewSSHBastionHandler(svc).WithEvents(events, sshEventsMaxWait), keys: keys,
		denyList: handler.NewSSHBastionDenyListHandler(edge), service: svc, events: events, closures: store}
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
// was lost, and starts the push of changes to live tunnels. The returned stop writes what is still counted before it returns.
func startSSHTunnelSweeper(cfg config.AppConfig, sqlStore storage.PlatformStore, parts sshBastionParts) func() {
	bastion := parts.service
	ctx, cancel := context.WithCancel(context.Background())
	var running sync.WaitGroup
	if bastion != nil {
		running.Go(func() { bastion.RunRefusalFlush(ctx, sshtunnel.DefaultRefusalFlushInterval) })
	}
	if sqlStore != nil && cfg.Features().Enabled(ctx, features.SSHBastion) {
		sweeper := sshtunnel.NewSweeper(sshtunnel.NewPostgresStore(sqlStore.DB()), sshtunnel.DefaultSweepInterval, sshtunnel.DefaultRetention())
		go sweeper.Run(ctx)
	}
	stopPush := startSSHTunnelPusher(cfg, parts)
	return func() {
		stopPush()
		cancel()
		running.Wait()
	}
}

// noop is the stop function of a pusher that was never started.
func noop() {
	// nothing was started, so there is nothing to stop
}

// startSSHTunnelPusher listens for changes a live tunnel depends on, from any
// replica, and pushes the closures they cause to the bastion's long-poll. It
// runs only while sshbastion is on and the bastion is wired; if the listener
// cannot start, the periodic recheck still closes tunnels, only later.
func startSSHTunnelPusher(cfg config.AppConfig, bastion sshBastionParts) func() {
	if bastion.service == nil || bastion.events == nil || bastion.closures == nil || cfg.PlatformDBURL == "" || listenerConnections(cfg) == 0 {
		return noop
	}
	listener := sshtunnel.NewListener(cfg.PlatformDBURL)
	ctx, cancel := context.WithCancel(context.Background())
	var running sync.WaitGroup
	running.Go(func() {
		// Serve waits for the database; stopping closes the listener, which ends the wait.
		if err := sshtunnel.NewPusher(bastion.service, bastion.closures, bastion.events, log.Printf).Serve(ctx, listener); err != nil {
			log.Printf("WARN: ssh tunnel push is off, tunnels close on the periodic recheck: %v", err)
		}
	})
	return func() {
		cancel()
		_ = listener.Close()
		running.Wait()
	}
}
