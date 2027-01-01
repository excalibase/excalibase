//go:build integration

package apphost_test

import (
	"strconv"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/apphost"
)

func TestPGDeployStore_SaysWhetherAnAppMayRunUnderAnotherName(t *testing.T) {
	_, app := namedApp(t, "proj_deploy_name", apphost.StatusRunning)
	deploys := apphost.NewPostgresDeployStore(sharedDB)
	want := func(when string, expected map[string]bool) {
		t.Helper()
		for name, other := range expected {
			if got, err := deploys.RanUnderOtherName(app.ProjectID, app.ID, name); err != nil || got != other {
				t.Errorf("%s, as %q: %t (%v), want %t", when, name, got, err, other)
			}
		}
	}
	made := 0
	add := func(name, status string) {
		t.Helper()
		made++
		deploy := sampleDeploy(app.ProjectID, app.ID, strconv.Itoa(made))
		deploy.Spec.AppName = name
		if err := deploys.Create(deploy); err != nil {
			t.Fatal(err)
		}
		if err := deploys.Finish(deploy.ID, status, "", time.Now(), ""); err != nil {
			t.Fatal(err)
		}
	}
	want("never deployed", map[string]bool{"web": false})
	add("web", apphost.DeployStatusSucceeded)
	want("deployed", map[string]bool{"web": false, "shop": true})
	add("shop", apphost.DeployStatusFailed)
	want("a deploy under the new name failed", map[string]bool{"web": true, "shop": true})
	add("shop", apphost.DeployStatusSucceeded)
	want("deployed under the new name", map[string]bool{"web": true, "shop": false})
	add("", apphost.DeployStatusSucceeded)
	want("a deploy without a name", map[string]bool{"shop": true})
}
