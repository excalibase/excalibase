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

var innerNames = []string{"10.43", "platform-db", "svc.cluster", "9f8e7d6c5b4a", "web-7d9f4c", "fast-ssd"}

func joinedRefusals() map[string]error {
	store := errors.New("begin transition: dial tcp 10.43.7.9:5432: connect: connection refused (platform-db-rw.excalibase.svc.cluster.local)")
	joined := func(refusal error) error { return errors.Join(refusal, store) }
	return map[string]error{
		"over plan":         joined(domain.Refuse(service.ErrAppOverPlan, "the FREE plan allows at most 1")),
		"disk above plan":   joined(apphost.ErrDiskAbovePlan),
		"disk holds more":   joined(service.ErrAppDiskUsageAbovePlan),
		"budget":            joined(storagebudget.ErrExceeded),
		"version":           fmt.Errorf("%w: %w", apphost.ErrAppVersionConflict, store),
		"state":             joined(apphost.ErrAppStatusConflict),
		"busy":              joined(apphost.ErrAppBusy),
		"project busy":      joined(storage.ErrProjectBusy),
		"not deployed":      joined(k8s.ErrAppNotDeployed),
		"not paused":        joined(k8s.ErrAppNotPaused),
		"single host image": fmt.Errorf("read 9f8e7d6c5b4a: the engine answered no configuration: %w", k8s.ErrAppImageUnreadable),
		"previews remain":   joined(apphost.ErrPreviewsRemain),
		"delete unasked":    joined(service.ErrAppDiskDeleteUnconfirmed),
		"copies remain":     fmt.Errorf("%w after 3m: web-7d9f4c-x2k", k8s.ErrAppPodsRemain),
	}
}

func assertNamesNothingInner(t *testing.T, rec *httptest.ResponseRecorder) {
	t.Helper()
	for _, inner := range innerNames {
		if strings.Contains(rec.Body.String(), inner) {
			t.Errorf("answer %d names %q: %s", rec.Code, inner, rec.Body)
		}
	}
}

// A deploy, resume or pause refused while the caller waits answers the refusal's sentence, never the chain.
func TestARefusedDeployResumeOrPauseNamesNothingInner(t *testing.T) {
	for name, refusal := range joinedRefusals() {
		for _, op := range []string{"deploy", "resume", "pause"} {
			t.Run(name+"/"+op, func(t *testing.T) {
				deployer := newFakeAppDeployer()
				deployer.lifecycleErr, deployer.deployErr = refusal, refusal
				rec := doDeployRequest(t, setupAppDeployRouter(t, deployer), http.MethodPost, appLifecyclePath(op))
				if rec.Code != http.StatusConflict && rec.Code != http.StatusServiceUnavailable {
					t.Errorf("status = %d: %s", rec.Code, rec.Body)
				}
				assertNamesNothingInner(t, rec)
			})
		}
	}
}

// What was cut from the answer is in the log, under the reference the answer carries.
func TestTheCutPartOfARefusalIsLoggedUnderTheAnswersReference(t *testing.T) {
	logged := captureLog(t)
	deployer := newFakeAppDeployer()
	deployer.lifecycleErr = joinedRefusals()["disk above plan"]

	rec := doDeployRequest(t, setupAppDeployRouter(t, deployer), http.MethodPost, appLifecyclePath("resume"))

	ref := rec.Header().Get(errorRefHeader)
	if ref == "" || !strings.Contains(logged.String(), ref) || !strings.Contains(logged.String(), "10.43.7.9") {
		t.Errorf("reference %q, log %q", ref, logged.String())
	}
}

// The disk routes answer 409 by the same rule, and keep the sentence that names the next step.
func TestARefusedDiskChangeNamesNothingInner(t *testing.T) {
	store := errors.New("dial tcp 10.43.7.9:5432: connection refused")
	for name, refusal := range map[string]error{
		"no disk":        errors.Join(service.ErrAppHasNoDisk, store),
		"not expandable": fmt.Errorf("%w: storage class %q does not allow volume expansion", k8s.ErrAppDiskNotExpandable, "fast-ssd"),
		"needs stop":     errors.Join(service.ErrAppDiskLowerNeedsStop, store),
		"unreadable":     errors.Join(domain.Refuse(k8s.ErrAppDiskUsageUnavailable, "stop the app to measure it"), store),
		"switching":      errors.Join(k8s.ErrAppDiskBusy, store),
		"below usage":    errors.Join(service.ErrAppDiskBelowUsage, store),
	} {
		t.Run(name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			NewAppDeployHandler(newFakeAppDeployer()).writeDiskError(rec, refusal)
			if rec.Code != http.StatusConflict {
				t.Errorf("status = %d: %s", rec.Code, rec.Body)
			}
			assertNamesNothingInner(t, rec)
		})
	}
}

// A 409 nobody worded anything for is the generic sentence, not the error.
func TestARefusalWithNoWordsIsAnsweredWithTheGenericSentence(t *testing.T) {
	rec := httptest.NewRecorder()
	writeRefusal(rec, errors.New("dial tcp 10.43.7.9:5432"), http.StatusConflict, "")
	if rec.Code != http.StatusConflict || rec.Header().Get(errorRefHeader) == "" {
		t.Errorf("answer %d %s", rec.Code, rec.Body)
	}
	assertNamesNothingInner(t, rec)
}
