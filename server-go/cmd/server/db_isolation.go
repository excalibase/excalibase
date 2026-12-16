package main

import (
	"github.com/excalibase/provisioning-poc/internal/handler"
	"log"

	"github.com/excalibase/provisioning-poc/internal/cfworkers"
	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/dbdns"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// newDBIsolationAPI is what the admin isolation routes answer before the
// endpoints are built (EXC-921): host-only on a single host, and "no public
// endpoints" on Kubernetes until wireDBIsolation replaces it.
// newDBIsolationHandler is the admin's isolate / restore, or nil where no quarantine pool is configured: the
// routes are then not mounted.
func newDBIsolationHandler(cfg config.AppConfig, audit storage.PlatformStore) *handler.AdminDBIsolationHandler {
	if !cfg.DBIsolateOffered() {
		return nil
	}
	return handler.NewAdminDBIsolationHandler(newDBIsolationAPI(cfg), audit)
}

func newDBIsolationAPI(cfg config.AppConfig) service.DBIsolationAPI {
	if cfg.ProvisionerMode == singleHostMode {
		return service.NewSingleHostIsolation()
	}
	return service.NewDBIsolationService(service.DBIsolationConfig{})
}

// newDBIsolationDNS builds the per-project record client from the scoped
// token; none configured, none built, and isolate is refused with the reason.
func newDBIsolationDNS(cfg config.AppConfig) (service.DBHostRecords, error) {
	if !cfg.DBIsolation.DNSConfigured() || cfg.DBEndpointDomain == "" {
		return nil, nil
	}
	zone, err := cfworkers.NewZoneClient(cfworkers.ZoneConfig{APIToken: cfg.DBIsolation.DNSToken, ZoneID: cfg.DBIsolation.DNSZoneID})
	if err != nil {
		return nil, err
	}
	records, err := dbdns.New(zone, cfg.DBEndpointDomain)
	if err != nil {
		return nil, err
	}
	return records, nil
}

// wireDBIsolation places every Service on its project's recorded pool, which
// renders exactly as before for the default pool, and serves the real API.
func wireDBIsolation(cfg config.AppConfig, deps *handlerDeps, sqlStore storage.PlatformStore,
	endpoints *service.DBEndpointService, republish service.PublicEndpointReconciler) {
	if !cfg.DBIsolateOffered() {
		return
	}
	pools, ok := sqlStore.(storage.DBAddressPoolStore)
	if !ok {
		log.Print("WARN: database isolation disabled: the platform store does not hold address pools")
		return
	}
	endpoints.UseAddressPools(pools, cfg.DBIsolation.Pool, cfg.DBIsolation.DefaultPool)
	endpoints.UseQuarantineAddress(cfg.DBIsolation.Address)
	records, err := newDBIsolationDNS(cfg)
	if err != nil {
		log.Fatalf("database isolation DNS: %v", err)
	}
	if records != nil {
		endpoints.UseIsolationDNS(records)
	}
	deps.dbIsolationHandler.SetAPI(service.NewDBIsolationService(service.DBIsolationConfig{
		Endpoints: endpoints, Republish: republish, Pools: pools, DNS: records,
		Pool: cfg.DBIsolation.Pool, Address: cfg.DBIsolation.Address,
	}))
}
