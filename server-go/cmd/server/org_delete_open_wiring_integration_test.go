//go:build integration

package main

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/adminconsole"
	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/handler"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage/postgres"
	"github.com/excalibase/provisioning-poc/internal/testutil"
	"github.com/excalibase/provisioning-poc/internal/testutil/pgstore"
)

// Staff hear of an organisation's delete that stays open only when the server reads the orders of its database. A
// second click on delete, which makes the order young again, does not say that it is over.
func TestTheServerReadsTheOpenOrgDeletes(t *testing.T) {
	src, err := os.ReadFile("main.go")
	if err != nil || !strings.Contains(string(src), "wireRetryEscalator(cfg, sqlStore, deps, provSvc, fnHandler)") {
		t.Fatal("runServer lost the alerts", err)
	}
	ctx, store := context.Background(), pgstore.New(t)
	if err := store.CreateUser(ctx, &domain.User{ID: "u-abuser", Username: "abuser", Email: "abuser@example.test", Role: "user",
		Active: true, PasswordHash: testutil.FixturePasswordHash()}); err != nil {
		t.Fatal(err)
	}
	if err := store.CreateOrg(ctx, &domain.Org{ID: "o-again", Name: "Again", Slug: "again", Tier: domain.Free, OwnerID: "u-abuser"}); err != nil {
		t.Fatal(err)
	}
	click := func(ago time.Duration) {
		t.Helper()
		if err := postgres.NewAdminConsole(store.DB()).Suspend(ctx, adminconsole.Suspension{UserID: "u-abuser", Email: "abuser@example.test",
			Reason: "abuse", Code: adminconsole.ReasonOther, At: time.Now().Add(-ago), DeleteOrg: "o-again"}, nil); err != nil {
			t.Fatal(err)
		}
	}
	alerts := service.NewAlertingService(t.TempDir())
	prov := service.NewProvisioningService(store, provisioner.NewFactory(), nil)
	wireRetryEscalator(config.AppConfig{}, store, &handlerDeps{alerts: alerts}, prov, &handler.FunctionHandler{})
	expect := func(when string, want int) {
		t.Helper()
		prov.RetryFailedRollbacks(ctx)
		if got := len(alerts.GetActiveAlerts()); got != want {
			t.Errorf("%s: %d alerts are open, want %d", when, got, want)
		}
	}
	click(time.Minute)
	expect("ordered a minute ago", 0)
	click(2 * time.Hour)
	expect("ordered two hours ago", 1)
	click(0)
	expect("clicked again, the organisation is still there", 1)
	if err := store.DeleteOrg(ctx, "o-again"); err != nil {
		t.Fatal(err)
	}
	expect("the organisation is gone", 0)
}
