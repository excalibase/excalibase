package main

import (
	"testing"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/storage"
	pgstore "github.com/excalibase/provisioning-poc/internal/storage/postgres"
)

// EXC-296: the engine exists only with the flag on over the Postgres platform
// store; everywhere else nothing is started.
func TestNewWorkflowsBuildsAnEngineOnlyWhereItCanRun(t *testing.T) {
	on := config.AppConfig{DarkFeatures: []features.Feature{features.Workflows}}
	cases := map[string]struct {
		cfg   config.AppConfig
		store storage.PlatformStore
		want  bool
	}{
		"flag off":          {config.AppConfig{}, &pgstore.Store{}, false},
		"no Postgres store": {on, nil, false},
		"flag on":           {on, &pgstore.Store{}, true},
	}
	for name, c := range cases {
		parts := newWorkflows(c.cfg, c.store, nil, nil)
		if (parts.engine != nil) != c.want || parts.handler == nil {
			t.Errorf("%s: engine=%v handler=%v", name, parts.engine != nil, parts.handler != nil)
		}
		if !c.want {
			startWorkflowEngine(parts)()
		}
	}
}
