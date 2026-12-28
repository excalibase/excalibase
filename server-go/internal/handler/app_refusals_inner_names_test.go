package handler

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/excalibase/provisioning-poc/internal/storagebudget"
)

// appInnerText is what a cluster or a store says of itself; no answer of an app route may hold any of appInnerNames.
const appInnerText = `Patch "https://10.43.0.1:443/apis/apps/v1/namespaces/proj-p1/deployments/appg-storefront": ` +
	`dial tcp 10.43.0.1:443: pod appg-storefront-7d9f, container 9f8e7d6c, registry.excalibase.svc:5000`

var appInnerNames = []string{"10.43", "appg-storefront", "proj-p1", "9f8e7d6c", "svc:5000"}

func assertNoInnerNames(t *testing.T, what string, rec *httptest.ResponseRecorder) {
	t.Helper()
	for _, inner := range appInnerNames {
		if strings.Contains(rec.Body.String(), inner) {
			t.Errorf("%s: %d names %q: %s", what, rec.Code, inner, rec.Body)
		}
	}
}

func TestSwitchBackAnswersNameNothingInner(t *testing.T) {
	copiesGone := fmt.Errorf("%w: %v", service.ErrSwitchBackNoStandby,
		fmt.Errorf("%w: appg-storefront has no ready copies to send traffic to", k8s.ErrAppRollout))
	routeFailed := fmt.Errorf("%w: %v", service.ErrSwitchBackRouteNotWritten, errors.New(appInnerText))
	cases := []struct {
		name   string
		err    error
		status int
		says   string
	}{
		{"the copies are gone", copiesGone, http.StatusConflict, service.ErrSwitchBackNoStandby.Error()},
		{"the route and the record both fail", errors.Join(routeFailed, service.UnrecordedSwitch(
			domain.Refuse(apphost.ErrAppVersionConflict, "it is at version %d, not %d", 9, 8))),
			http.StatusPreconditionFailed, "switch back again to record it: " + apphost.ErrAppVersionConflict.Error() + ": it is at version 9, not 8"},
		{"the project is busy at the record", service.UnrecordedSwitch(errors.Join(storage.ErrProjectBusy, errors.New(appInnerText))),
			http.StatusConflict, "switch back again to record it: " + storage.ErrProjectBusy.Error()},
		{"the version no longer validates", domain.Refuse(service.ErrSwitchBackInvalid, "%s", "port must be set"),
			http.StatusConflict, "cannot run again as the app is configured now: port must be set"},
		{"an image that was removed", errors.Join(service.ErrRollbackImageRemoved, errors.New(appInnerText)),
			http.StatusUnprocessableEntity, service.ErrRollbackImageRemoved.Error()},
	}
	for _, refusal := range []error{service.ErrSwitchBackNoStandby, service.ErrSwitchBackExpired, service.ErrSwitchBackTooOften,
		service.ErrSwitchBackInvalid, service.ErrSwitchBackDeployRunning, service.ErrSwitchBackShapeDiffers,
		service.ErrSwitchBackRestartRefused, service.ErrProjectOperationRunning, storage.ErrProjectBusy, apphost.ErrAppBusy} {
		cases = append(cases, struct {
			name   string
			err    error
			status int
			says   string
		}{refusal.Error(), errors.Join(fmt.Errorf("step: %w", refusal), errors.New(appInnerText)), http.StatusConflict, refusal.Error()})
	}
	for _, c := range cases {
		rec := postSwitchBack(switchBackRouter(&fakeSwitcher{err: c.err}, nil), `{"deployId":"dep-1"}`)
		if rec.Code != c.status || !strings.Contains(rec.Body.String(), c.says) {
			t.Errorf("%s: %d %s, want %d saying %q", c.name, rec.Code, rec.Body, c.status, c.says)
		}
		assertNoInnerNames(t, c.name, rec)
	}
}

func TestCanaryPromoteAndAbortNameNothingInner(t *testing.T) {
	for _, refusal := range []error{service.ErrCanaryNotRunning, service.ErrProjectOperationRunning, storage.ErrProjectBusy,
		apphost.ErrAppBusy, apphost.ErrAppVersionConflict} {
		for _, action := range []string{"promote", "abort"} {
			err := errors.Join(fmt.Errorf("step: %w", refusal), errors.New(appInnerText))
			rec := postCanary(canaryRouterWith(&fakeCanaries{err: err}, nil), action, "7")
			want := http.StatusConflict
			if refusal == apphost.ErrAppVersionConflict {
				want = http.StatusPreconditionFailed
			}
			if rec.Code != want || !strings.Contains(rec.Body.String(), refusal.Error()) {
				t.Errorf("%s %q: %d %s", action, refusal, rec.Code, rec.Body)
			}
			assertNoInnerNames(t, action+" "+refusal.Error(), rec)
		}
	}
}

func TestEveryDiskRefusalKeepsItsSentence(t *testing.T) {
	for _, refusal := range []error{apphost.ErrDiskAbovePlan, service.ErrAppHasNoDisk, k8s.ErrAppDiskNotExpandable,
		service.ErrAppDiskBelowUsage, service.ErrAppDiskLowerNeedsStop, service.ErrAppDiskUsageAbovePlan, storagebudget.ErrExceeded,
		k8s.ErrAppDiskUsageUnavailable, k8s.ErrAppDiskBusy, storage.ErrProjectBusy} {
		rec := httptest.NewRecorder()
		NewAppDeployHandler(newFakeAppDeployer()).writeDiskError(rec, errors.Join(fmt.Errorf("step: %w", refusal), errors.New(appInnerText)))
		if !strings.Contains(rec.Body.String(), refusal.Error()) {
			t.Errorf("%q: %d %s", refusal, rec.Code, rec.Body)
		}
		assertNoInnerNames(t, refusal.Error(), rec)
	}
}

// Publishing a domain joins what failed while its origin was taken back.
func TestABusyProjectAtADomainNamesNothingInner(t *testing.T) {
	rec := httptest.NewRecorder()
	writeDomainError(rec, errors.Join(storage.ErrProjectBusy, errors.New(appInnerText)))
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), storage.ErrProjectBusy.Error()) {
		t.Errorf("%d %s", rec.Code, rec.Body)
	}
	assertNoInnerNames(t, "domain", rec)
}
