package main

import (
	"database/sql"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/testutil/fakestore"
)

type countedStopLooks struct {
	*apphost.PostgresAppStore
	n atomic.Int64
}

func (c *countedStopLooks) ListPausing() ([]*apphost.App, error) {
	c.n.Add(1)
	return nil, nil
}

// The server starts the pass that ends cut-off stops, beside the sweep of deploys, and stops it with it.
func TestTheServerStartsTheStopFinisher(t *testing.T) {
	db, err := sql.Open("postgres", "postgres://x:x@127.0.0.1:1/x?sslmode=disable")
	if err != nil {
		t.Fatal(err)
	}
	db.Close()
	apps := &countedStopLooks{PostgresAppStore: apphost.NewPostgresAppStore(db)}
	deploys := service.NewAppDeployService(apps, apphost.NewPostgresDeployStore(db),
		k8s.NewMockClient(), fakestore.NewInstances(), nil, k8s.AppRenderOptions{})
	synctest.Test(t, func(t *testing.T) {
		stop := startAppRolloutSweeper(config.AppConfig{AppHostingEnabled: true}, nil, deploys)
		time.Sleep(time.Minute + time.Second)
		synctest.Wait()
		stop()
		looked := apps.n.Load()
		time.Sleep(time.Hour)
		if looked == 0 || apps.n.Load() != looked {
			t.Errorf("%d looks in a minute, %d after the stop", looked, apps.n.Load()-looked)
		}
	})
}
