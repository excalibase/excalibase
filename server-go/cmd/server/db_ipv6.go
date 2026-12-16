package main

import (
	"log"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// dbIPv6Config is what each public database's own IPv6 address needs
// (EXC-925). The AAAA record is written with the isolation's DNS token; none
// configured, none built, and a publish with the flag on is refused.
func dbIPv6Config(cfg config.AppConfig, store any) (service.DBIPv6Config, bool, error) {
	addresses, ok := store.(storage.DBIPv6AddressStore)
	if !ok {
		return service.DBIPv6Config{}, false, nil
	}
	ipv6Range, err := cfg.DBIPv6.Range()
	if err != nil {
		return service.DBIPv6Config{}, false, err
	}
	records, err := newDBIsolationDNS(cfg)
	if err != nil {
		return service.DBIPv6Config{}, false, err
	}
	ipv6Config := service.DBIPv6Config{
		Store: addresses, Range: ipv6Range, MetalLBPool: cfg.DBIPv6.MetalLBPool,
	}
	if dual, ok := records.(service.DBIPv6Records); ok {
		ipv6Config.DNS = dual
	}
	return ipv6Config, true, nil
}

// wireDBIPv6 gives public databases their own IPv6 address where its settings are given; without
// them every Service renders as before.
func wireDBIPv6(cfg config.AppConfig, sqlStore storage.PlatformStore, endpoints *service.DBEndpointService) {
	if !cfg.DBIPv6Offered() {
		return
	}
	ipv6Config, ok, err := dbIPv6Config(cfg, sqlStore)
	if err != nil {
		log.Fatalf("database IPv6: %v", err)
	}
	if !ok {
		log.Print("WARN: database IPv6 disabled: the platform store does not hold IPv6 addresses")
		return
	}
	endpoints.UseIPv6(ipv6Config)
}
