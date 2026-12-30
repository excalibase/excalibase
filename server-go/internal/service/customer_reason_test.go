package service

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/orgguard"
)

const (
	refusedPull = `ErrImagePull: failed to pull and unpack image "registry.excalibase.internal/p/web@sha256:aa": failed to authorize: failed to fetch oauth token: unexpected status from POST request to http://10.0.0.10/internal/registry/token: 403 Forbidden`
	clientFault = `Post "https://10.43.0.1:443/apis/apps/v1/namespaces/org1-p1/deployments": dial tcp 192.168.1.4:443, kube-apiserver.internal.example /var/run/secrets/token`
)

// namesNothingInner fails when a text a customer reads names a place of ours.
func namesNothingInner(t *testing.T, what, got string) {
	t.Helper()
	for _, bad := range []string{"registry.excalibase.internal", "10.0.0.10", "10.43.", "192.168.", "/internal/registry", "kube-apiserver", "/var/run", "/apis/", "node-b"} {
		if strings.Contains(got, bad) {
			t.Errorf("%s: %q names %q", what, got, bad)
		}
	}
	if got == "" || len(got) > 600 {
		t.Errorf("%s: a reason of %d bytes", what, len(got))
	}
}

// ownImageAsksNothing: the customer chose no name for an image we built and cannot make it public.
func ownImageAsksNothing(t *testing.T, what, got string) {
	t.Helper()
	namesNothingInner(t, what, got)
	for _, advice := range []string{"image name", "public", "credential"} {
		if strings.Contains(got, advice) {
			t.Errorf("%s: %q speaks of %q", what, got, advice)
		}
	}
}

// EXC-1386, fault 1: an app with a disk whose node cannot pull, by who owns the image.
func TestAPreparedSwitchWhoseNodeCannotPullNamesNothingInner(t *testing.T) {
	for _, image := range []string{"", "ghcr.io/acme/storefront:1.4.1", "registry.lab.local:5000/acme/storefront:1"} {
		app := sampleDiskApp()
		internal := testInternalRegistry(t)
		own := image == ""
		origin := ciOrigin()
		if own {
			built, err := internal.Image(app.ProjectID, app.Name, resolvedDigest)
			if err != nil {
				t.Fatal(err)
			}
			image, origin = built, gitBuildOrigin()
		}
		svc, deploys, kube := newDiskDeployService(t, app, 20)
		svc.SetInternalRegistry(internal)
		svc.SetImageResolver(&stubResolver{digest: resolvedDigest})
		kube.PrepareSwitchErr = fmt.Errorf("%w: storefront cannot pull its image on the node: %s", k8s.ErrPrepareSwitch, refusedPull)
		deploy, err := svc.DeployImage(context.Background(), app.ProjectID, app.ID, image, origin)
		if err != nil {
			t.Fatal(err)
		}
		got := waitForDeployStatus(t, deploys, deploy.ID, apphost.DeployStatusFailed).FailureReason
		if own {
			ownImageAsksNothing(t, image, got)
		} else {
			namesNothingInner(t, image, got)
		}
		if !strings.Contains(got, "image could not be pulled") {
			t.Errorf("%s: %q does not say why", image, got)
		}
	}
}

// restoreAfter runs a failing deploy over a serving one and answers the report of what became of it.
func restoreAfter(t *testing.T, fail func(*k8s.MockClient, *apphost.Deploy)) *apphost.RollbackReport {
	t.Helper()
	app, svc, deploys, kube, image := gitBuiltApp(t)
	fail(kube, seedServingDeploy(t, deploys, app, image))
	deploy, err := svc.DeployImage(context.Background(), app.ProjectID, app.ID, image, gitBuildOrigin())
	if err != nil {
		t.Fatal(err)
	}
	failed := waitForDeployStatus(t, deploys, deploy.ID, apphost.DeployStatusFailed)
	namesNothingInner(t, "the deploy", failed.FailureReason)
	report := reportOf(t, deploys, failed.ID).Rollback
	if report == nil || report.Outcome != apphost.RollbackFailed {
		t.Fatalf("rollback %+v, want failed", report)
	}
	return report
}

// EXC-1386, fault 2: the version put back does not become healthy.
func TestARestoredVersionThatStaysUnhealthySaysWhyWithoutInnerNames(t *testing.T) {
	for raw, want := range map[string]string{
		refusedPull: "image could not be pulled",
		"CrashLoopBackOff: back-off restarting failed container on node-b": "keeps crashing",
		"HealthCheckRejected: the health check GET /up on port 3000 answered HTTP 404 on every check for 2m0s (12 checks); the app is running but does not serve that path: fix healthCheckPath or serve it": "the health check GET /up on port 3000 answered HTTP 404",
		"container exc-web-1 keeps exiting (restarted 3 times, last exit code 1)": "keeps crashing",
		clientFault: "ref ",
	} {
		report := restoreAfter(t, func(kube *k8s.MockClient, previous *apphost.Deploy) {
			kube.AppRolloutFunc = func(_ context.Context, _, _, id string, _ time.Duration) error {
				if id == previous.ID {
					return fmt.Errorf("%w: storefront %s", k8s.ErrAppRollout, raw)
				}
				return fmt.Errorf("%w: boom", k8s.ErrAppRollout)
			}
		})
		ownImageAsksNothing(t, "restore", report.Detail)
		if !strings.HasPrefix(report.Detail, "Revision 1 was put back but did not become healthy: ") || !strings.Contains(report.Detail, want) {
			t.Errorf("%.40s: %q, want %q in it", raw, report.Detail, want)
		}
	}
}

// The restore itself fails, or there is nothing to go back to and the new copies cannot be stopped.
func TestARestoreThatFailsItselfNamesNothingInner(t *testing.T) {
	report := restoreAfter(t, func(kube *k8s.MockClient, _ *apphost.Deploy) {
		kube.AppRolloutFunc = func(context.Context, string, string, string, time.Duration) error { return k8s.ErrAppRollout }
		kube.RollBackErr = errors.New(clientFault)
	})
	namesNothingInner(t, "restore", report.Detail)

	app, svc, deploys, kube, image := gitBuiltApp(t)
	kube.AppRolloutErr[rolloutKey(app, testDeployNamespace)] = k8s.ErrAppRollout
	kube.RollBackErr = errors.New(clientFault)
	deploy, err := svc.DeployImage(context.Background(), app.ProjectID, app.ID, image, gitBuildOrigin())
	if err != nil {
		t.Fatal(err)
	}
	failed := waitForDeployStatus(t, deploys, deploy.ID, apphost.DeployStatusFailed)
	namesNothingInner(t, "stop the first deploy's copies", reportOf(t, deploys, failed.ID).Rollback.Detail)
}

func TestAPreDeployThatCannotRunNamesNothingInner(t *testing.T) {
	for _, failure := range []string{refusedPull, `Unschedulable: no node can run runtime class "gvisor": 0/3 nodes are available: node-b had a taint`, clientFault} {
		app, svc, deploys, kube, image := gitBuiltApp(t)
		app.PreDeployCommand = []string{"migrate"}
		kube.PreDeployResult = k8s.PreDeployResult{Failure: failure}
		deploy, err := svc.DeployImage(context.Background(), app.ProjectID, app.ID, image, gitBuildOrigin())
		if err != nil {
			t.Fatal(err)
		}
		got := waitForDeployStatus(t, deploys, deploy.ID, apphost.DeployStatusFailed).FailureReason
		ownImageAsksNothing(t, "pre-deploy", got)
		if !strings.HasPrefix(got, "the pre-deploy command could not run: ") {
			t.Errorf("%q", got)
		}
	}
}

// Every other step of a deploy: only words our own code wrote for the customer are shown.
func TestAFailedStepShowsOnlyWordsWrittenForTheCustomer(t *testing.T) {
	leaking := errors.New(clientFault)
	hidden := map[string]error{
		"a client error":                     fmt.Errorf("apply app workload: %w", leaking),
		"a disk job":                         fmt.Errorf("create the app's disk: %w: %s", k8s.ErrAppDiskJob, refusedPull),
		"the spare's secret":                 fmt.Errorf("get the new version ready before the switch: %w", leaking),
		"a single host's pull":               fmt.Errorf("apply app workload: %w: pull %s", k8s.ErrAppImagePull, refusedPull),
		"the account check":                  fmt.Errorf("%w: %w", orgguard.ErrCheckUnavailable, leaking),
		"a secret not readable":              fmt.Errorf("%w: resolve secret for %q: %w", k8s.ErrRenderApp, "KEY", leaking),
		"a pull credential":                  fmt.Errorf("read the pull credential for ghcr.io: %w", leaking),
		"a changed credential":               errors.Join(errPullAuthChanged, leaking),
		"a very long text":                   errors.New(strings.Repeat(clientFault, 20000)),
		"several addresses":                  errors.New("10.0.0.10, 10.43.0.1 and 192.168.1.4 refused"),
		"an address cut in the middle":       errors.New("dial tcp 10.43."),
		"nothing at all":                     errors.New(""),
		"a registry that is silent":          fmt.Errorf("read the app's deployment: %w", context.DeadlineExceeded),
		"a health check in a client's error": fmt.Errorf("HealthCheckRejected: the health check GET %s", clientFault),
	}
	for name, err := range hidden {
		namesNothingInner(t, name, deployFailureReason("dep-1", err, "org1-p1"))
	}
	for name, want := range map[string]struct {
		err  error
		says string
	}{
		"our refusal":            {said("the deploy was interrupted; deploy again"), "interrupted"},
		"a suspended org":        {fmt.Errorf("the app was busy: %w", orgguard.ErrOrgSuspended), orgguard.ErrOrgSuspended.Error()},
		"a disk over the plan":   {domain.Refuse(ErrAppDiskUsageAbovePlan, "it holds 3Gi and the plan allows 1Gi"), "3Gi"},
		"a secret with no value": {domain.Refuse(k8s.ErrRenderApp, "resolve secret for %q: no value is stored", "KEY"), `"KEY": no value is stored`},
		"a secret not readable":  {fmt.Errorf("%w: %w", domain.Refuse(k8s.ErrRenderApp, "resolve secret for %q: it could not be read", "KEY"), leaking), `resolve secret for "KEY"`},
		"a single host's limit":  {domain.Refuse(k8s.ErrUnsupportedWorkload, "exactly one container is run"), "one container"},
	} {
		got := deployFailureReason("dep-1", want.err, "org1-p1")
		namesNothingInner(t, name, got)
		if !strings.Contains(got, want.says) {
			t.Errorf("%s: %q, want %q in it", name, got, want.says)
		}
	}
}

// A cluster that cannot fence an app is the operator's to repair, and the agent is told so from the reason.
func TestAClusterWithoutNetworkPoliciesKeepsItsOwnSentence(t *testing.T) {
	for _, raw := range []string{
		`apply app workload: no matches for kind "CiliumNetworkPolicy" in version "cilium.io/v2"`,
		`apply app egress policy: the server could not find the requested resource (post ciliumnetworkpolicies.cilium.io)`,
	} {
		if got := deployFailureReason("dep-1", errors.New(raw)); got != domain.MsgNoNetworkPolicies {
			t.Errorf("%q read as %q", raw, got)
		}
	}
}

// A resume waits for health too, and records its failure on the app.
func TestAResumeThatFailsNamesNothingInner(t *testing.T) {
	for _, cause := range []error{
		fmt.Errorf("%w: web %s", k8s.ErrAppRollout, refusedPull),
		fmt.Errorf("%w: %s", k8s.ErrAppDiskJob, refusedPull),
	} {
		f := newLifecycleFixture(t, apphost.StatusStopped)
		runs := captureLifecycleRuns(f)
		f.kube.AppResumeErr = cause
		if _, err := f.svc.ResumeAppInBackground(context.Background(), f.app.ProjectID, f.app.ID, "dev"); err != nil {
			t.Fatal(err)
		}
		(*runs)[0]()
		failure := f.stored().LifecycleFailure
		if failure == nil {
			t.Fatal("no failure recorded")
		}
		namesNothingInner(t, "resume", failure.Reason)
		if !strings.HasPrefix(failure.Reason, "the resume did not complete") {
			t.Errorf("%q", failure.Reason)
		}
	}
}
