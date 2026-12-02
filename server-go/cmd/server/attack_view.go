package main

import (
	"net/http"
	"net/netip"
	"time"

	"github.com/excalibase/provisioning-poc/internal/attackview"
	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/service"
)

// newAttackView reads the chart's Loki. Without LOKI_URL it has no reader and
// answers "no data source"; on a single host it answers "host-only" (EXC-924).
func newAttackView(cfg config.AppConfig, directory attackview.Directory) *attackview.Service {
	view := &attackview.Service{Directory: directory, ClusterOf: databaseCluster, SingleHost: cfg.ProvisionerMode == string(domain.ModeDocker), Now: time.Now}
	for _, entry := range cfg.DBEdgeAddresses {
		// Validate refused anything else at boot.
		if address, err := netip.ParseAddr(entry); err == nil {
			view.EdgeAddresses = append(view.EdgeAddresses, address)
		}
	}
	if cfg.LokiURL != "" {
		view.Reader = service.NewLokiReader(cfg.LokiURL, &http.Client{})
	}
	return view
}

func databaseCluster(database attackview.Database) string {
	return service.DatabaseClusterName(database.MySQL, database.ProjectID)
}
