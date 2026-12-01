package main

import (
	"net/http"
	"time"

	"github.com/excalibase/provisioning-poc/internal/attackview"
	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/service"
)

// newAttackView reads the chart's Loki. Without LOKI_URL it has no reader and
// answers "no data source"; on a single host it answers "host-only" (EXC-924).
func newAttackView(cfg config.AppConfig, directory attackview.Directory) *attackview.Service {
	view := &attackview.Service{Directory: directory, SingleHost: cfg.ProvisionerMode == "docker", Now: time.Now}
	if cfg.LokiURL != "" {
		view.Reader = service.NewLokiReader(cfg.LokiURL, &http.Client{})
	}
	return view
}
