package main

import (
	"context"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/sites"
	"github.com/excalibase/provisioning-poc/internal/testutil/sitestest"
)

// What /api/config reports as sitesserver is what sites.Service does with a server site, for every mix of the
// settings it reads: the two cannot drift (EXC-1107). The service gets a publisher and an outbound client exactly
// where newSitesService builds them (cfg.SitesAvailable()) and the Worker name from the same setting.
func TestServerSitesOffered_MatchesWhatTheServiceDoes(t *testing.T) {
	complete := config.SitesConfig{AccountID: "a", APIToken: "t", DispatchNamespace: "n", BaseDomain: "excalibase.app", HostsKVNamespaceID: "k"}
	for _, enabled := range []bool{false, true} {
		for _, worker := range []string{"", "sites-outbound"} {
			cfg := config.AppConfig{SitesEnabled: enabled, Sites: complete}
			cfg.Sites.OutboundWorker = worker
			store := sitestest.NewMemoryStore()
			options := sites.Options{BaseDomain: "excalibase.app", SpoolDir: t.TempDir(), Flags: features.NewStatic(), Code: store,
				OutboundWorker: cfg.Sites.OutboundWorker}
			var publisher sites.Publisher
			if cfg.SitesAvailable() {
				publisher = sitestest.NewPublisher()
				options.Outbound = &sitestest.Outbound{Worker: worker}
			}
			service, err := sites.NewService(store, publisher, sitestest.NewOrigins(), options)
			if err != nil {
				t.Fatalf("NewService: %v", err)
			}
			if got, want := service.ServerSitesOn(context.Background()), cfg.ServerSitesOffered(); got != want {
				t.Errorf("enabled=%v worker=%q: the service says %v, the config reports %v", enabled, worker, got, want)
			}
		}
	}
}
