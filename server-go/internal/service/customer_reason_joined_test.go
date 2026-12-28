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
	"github.com/excalibase/provisioning-poc/internal/storagebudget"
	"github.com/excalibase/provisioning-poc/internal/testutil/fakestore"
	"github.com/excalibase/provisioning-poc/internal/trust"
	"github.com/excalibase/provisioning-poc/internal/vaultclient"
	"github.com/excalibase/provisioning-poc/pkg/vault"
)

// podNames are what a runtime puts after "still running".
const podNames = "web-7d9f4c-x2k, exc-web-1"

func namesNoCopy(t *testing.T, what, got string) {
	t.Helper()
	namesNothingInner(t, what, got)
	for _, bad := range []string{"7d9f4c", "exc-web-1"} {
		if strings.Contains(got, bad) {
			t.Errorf("%s: %q names the copy %q", what, got, bad)
		}
	}
}

// secondStopFails lets the stop before the measuring pass and fails the one after it.
type secondStopFails struct {
	*k8s.MockClient
	calls int
	fail  error
}

func (s *secondStopFails) WaitForAppPodsGone(ctx context.Context, ns, id string, d time.Duration) error {
	s.calls++
	if s.calls > 1 {
		return s.fail
	}
	return s.MockClient.WaitForAppPodsGone(ctx, ns, id, d)
}

// A second step fails after a refusal: the refusal is read, the failure behind it is not.
func TestAnOverPlanDiskWhoseSecondStopFailsShowsOnlyTheRefusal(t *testing.T) {
	for name, fail := range map[string]error{
		"a client error":           errors.New("list app pods: " + clientFault),
		"copies that do not stop":  fmt.Errorf("%w after 1m0s: %s", k8s.ErrAppPodsRemain, podNames),
		"a cluster that says much": errors.New(strings.Repeat(clientFault, 5000)),
	} {
		svc, deploys, kube, app := overPlanDeploy(t, 1<<30, 3<<30)
		runtime := &secondStopFails{MockClient: kube, fail: fail}
		svc.runtime = runtime
		d, err := svc.DeployApp(context.Background(), app.ProjectID, app.ID, "dev")
		if err != nil {
			t.Fatal(err)
		}
		if runtime.calls < 2 {
			t.Fatalf("%s: %d stops, the second never ran", name, runtime.calls)
		}
		got := deploys.getByID(d.ID).FailureReason
		namesNoCopy(t, name, got)
		if !strings.Contains(got, "it holds 3Gi and the plan allows 1Gi") {
			t.Errorf("%s: %q lost the refusal", name, got)
		}
	}
}

func TestAnOverPlanDiskWhoseFirstStopFailsNamesNothingInner(t *testing.T) {
	for _, which := range []string{"pause", "wait"} {
		svc, deploys, kube, app := overPlanDeploy(t, 1<<30, 3<<30)
		if which == "pause" {
			kube.AppPauseErr = errors.New(clientFault)
		} else {
			kube.AppPodsGoneErr = fmt.Errorf("list app pods: %s", clientFault)
		}
		d, err := svc.DeployApp(context.Background(), app.ProjectID, app.ID, "dev")
		if err != nil {
			t.Fatal(err)
		}
		namesNothingInner(t, which, deploys.getByID(d.ID).FailureReason)
	}
}

// Copies that never stop: the reason names no pod and no container, for a deploy and a pause.
func TestCopiesThatNeverStopAreNotNamed(t *testing.T) {
	remain := fmt.Errorf("%w after 1m0s: %s", k8s.ErrAppPodsRemain, podNames)
	svc, deploys, kube, app := overPlanDeploy(t, 20<<30, 0)
	kube.AppPruneErr = remain
	d, err := svc.DeployApp(context.Background(), app.ProjectID, app.ID, "dev")
	if err != nil {
		t.Fatal(err)
	}
	got := deploys.getByID(d.ID).FailureReason
	namesNoCopy(t, "a renamed app with a disk", got)
	if !strings.HasPrefix(got, k8s.ErrAppPodsRemain.Error()) || !strings.Contains(got, "earlier name") {
		t.Errorf("deploy: %q", got)
	}
	if paused := lifecycleFailureReason("a1", OperationPause, remain, false); paused != k8s.ErrAppPodsRemain.Error() {
		t.Errorf("pause: %q", paused)
	}
}

// A refusal joined or wrapped to anything reads as the refusal's own sentence, deploy and resume alike.
func TestARefusalBringsNothingThatIsJoinedOrWrappedToIt(t *testing.T) {
	_, routeErr := apphost.Route{}.Hostname("web", "p1")
	refusals := map[string]error{
		"disk above the plan":   apphost.CheckDiskWithinPlan(&apphost.AppDisk{MountPath: "/data", Size: "3Gi"}, 1<<30),
		"no disks on the plan":  apphost.CheckDiskWithinPlan(&apphost.AppDisk{MountPath: "/data", Size: "3Gi"}, 0),
		"disk holds too much":   domain.Refuse(ErrAppDiskUsageAbovePlan, "it holds %s and the plan allows %s", "3Gi", "1Gi"),
		"too many copies":       &overPlanError{tier: domain.Free, allowed: 1},
		"no route":              routeErr,
		"the platform's words":  said("the deploy was interrupted; deploy again"),
		"a deploy is starting":  ErrAppDeployStarting,
		"the project is busy":   ErrProjectOperationRunning,
		"the app is not paused": k8s.ErrAppNotPaused,
		"no room":               storagebudget.ErrExceeded,
		"canary already serves": errCanaryServes,
	}
	for name, refusal := range refusals {
		for how, err := range map[string]error{
			"joined":  errors.Join(refusal, errors.New(clientFault)),
			"wrapped": fmt.Errorf("%s: %w: %s", clientFault, refusal, clientFault),
			"after":   errors.Join(errors.New(clientFault), refusal),
		} {
			deploy := deployFailureReason("dep-1", err)
			resume := lifecycleFailureReason("a1", OperationResume, err, false)
			for where, got := range map[string]string{"deploy": deploy, "resume": resume} {
				namesNothingInner(t, name+" "+how+" "+where, got)
				if strings.Contains(got, "(ref ") || strings.HasSuffix(got, "try again") && !strings.Contains(refusal.Error(), "try again") {
					t.Errorf("%s %s %s: the refusal was lost: %q", name, how, where, got)
				}
			}
		}
	}
}

// Two disks made at the same moment, or a count that fails: the sentence says to try again.
func TestASecondDiskMadeAtTheSameMomentSaysToTryAgain(t *testing.T) {
	for _, cause := range []error{storagebudget.ErrBudgetBusy, storagebudget.ErrCountFailed} {
		err := fmt.Errorf("create the app's disk: %w", errors.Join(cause, errors.New(clientFault)))
		if got := deployFailureReason("dep-1", err, "org1-p1"); got != cause.Error() {
			t.Errorf("deploy: %q, want %q", got, cause)
		}
		if got := lifecycleFailureReason("a1", OperationResume, err, false); got != cause.Error() {
			t.Errorf("resume: %q, want %q", got, cause)
		}
	}
}

// A database login that is still being made is something to wait for, not a fault.
func TestADatabaseLoginStillBeingMadeSaysToDeployAgain(t *testing.T) {
	app := sampleDeployApp()
	app.Env = []apphost.EnvVar{{Name: "DATABASE_URL", Kind: apphost.KindReference,
		Reference: &apphost.ReferenceTarget{SourceKind: apphost.SourceDatabase, SourceName: "maindb", Variable: "DATABASE_URL"}}}
	svc, deploys, _ := newDeployTestService(t, app)
	instance := svc.instances.(*fakestore.Instances).Items[app.ProjectID]
	instance.DatabaseName, instance.SSLMode, instance.Status = "maindb", "require", string(domain.StatusActive)
	svc.resolver = NewAppEnvResolver(&loginNotFiled{}, svc.instances)
	d, err := svc.DeployApp(context.Background(), app.ProjectID, app.ID, "dev")
	if err != nil {
		t.Fatal(err)
	}
	got := deploys.getByID(d.ID).FailureReason
	if !strings.Contains(got, `"DATABASE_URL"`) || !strings.Contains(got, "deploy again in a few minutes") {
		t.Errorf("%q", got)
	}
}

type loginNotFiled struct{ vaultclient.VaultClient }

func (loginNotFiled) Get(string) (map[string]string, error) { return nil, vault.ErrNotFound }

// lineWith is the log line that holds the reference the sentence gives.
func lineWith(t *testing.T, logged, sentence string) string {
	t.Helper()
	_, after, found := strings.Cut(sentence, "(ref ")
	if !found {
		t.Fatalf("no reference in %q", sentence)
	}
	ref, _, _ := strings.Cut(after, ")")
	for line := range strings.SplitSeq(logged, "\n") {
		if strings.Contains(line, "(ref "+ref+")") {
			return line
		}
	}
	t.Fatalf("ref %s is in no log line: %q", ref, logged)
	return ""
}

func TestTheReferenceOfADeployStandsInItsLogLine(t *testing.T) {
	logged := captureLog(t)
	svc, _, _, _ := overPlanDeploy(t, 1<<30, 0)
	for name, sentence := range map[string]func() string{
		"a failed step": func() string { return deployFailureReason("dep-1", errors.New(clientFault)) },
		"a disk job": func() string {
			return deployFailureReason("dep-1", fmt.Errorf("%w: %s", k8s.ErrAppDiskJob, clientFault))
		},
		"a deploy's step": func() string {
			return svc.failureReason(&apphost.Deploy{ID: "dep-2"}, errors.New(clientFault), "org1-p1")
		},
	} {
		before := len(logged())
		got := sentence()
		if line := lineWith(t, logged()[before:], got); !strings.Contains(line, "kube-apiserver") {
			t.Errorf("%s: the line with the reference does not say why: %q", name, line)
		}
	}
}

// The reverse: a resume. The line with the reference is the one with the cluster's text.
func TestTheReferenceOfAResumeStandsInItsLogLine(t *testing.T) {
	logged := captureLog(t)
	f := newLifecycleFixture(t, apphost.StatusStopped)
	runs := captureLifecycleRuns(f)
	f.kube.AppResumeErr = fmt.Errorf("%w: %s", k8s.ErrAppDiskJob, strings.Repeat(clientFault, 5000))
	if _, err := f.svc.ResumeAppInBackground(context.Background(), f.app.ProjectID, f.app.ID, "dev"); err != nil {
		t.Fatal(err)
	}
	(*runs)[0]()
	reason := f.stored().LifecycleFailure.Reason
	namesNothingInner(t, "one megabyte from the cluster", reason)
	if line := lineWith(t, logged(), reason); !strings.Contains(line, "kube-apiserver") {
		t.Errorf("the line with the reference does not say why: %.200q", line)
	}
}

// What must stay clear to a customer after the change.
func TestAFailedRolloutStillSaysWhatToDo(t *testing.T) {
	for raw, says := range map[string]string{
		`InvalidImageName: Failed to apply default image tag`:                       "image name",
		`ErrImagePull: 401 Unauthorized`:                                            "image name",
		"CrashLoopBackOff: back-off 40s restarting failed container":                "keeps crashing",
		"container exc-web-1 keeps exiting (restarted 3 times, last exit code 1)":   "keeps crashing",
		"web did not become ready within 10m0s":                                     "did not become ready",
		`Unschedulable: no node can run runtime class "gvisor": 3 Insufficient cpu`: domain.MsgNoRoomYet,
		"HealthCheckRejected: the health check GET /up on port 3000 answered HTTP 404 on every check for 2m0s (12 checks); " +
			"the app is running but does not serve that path: fix healthCheckPath or serve it": "GET /up on port 3000",
	} {
		got := deployFailureReason("dep-1", fmt.Errorf("%w: web %s", k8s.ErrAppRollout, raw))
		namesNoCopy(t, raw, got)
		if !strings.Contains(got, says) {
			t.Errorf("%q read as %q, want %q in it", raw, got, says)
		}
	}
}

// Every refusal that words itself, or has one sentence, is found however it is wrapped.
func TestTheOtherRefusalsAreStillRead(t *testing.T) {
	for _, refusal := range []error{
		&trust.VerificationRequiredError{Message: "Verify your account to deploy."},
		k8s.ErrCanaryRunning, k8s.ErrAppNotDeployed, apphost.ErrLocalRegistryNeedsDigest,
	} {
		if got := deployFailureReason("dep-1", fmt.Errorf("%s: %w", clientFault, refusal)); got != refusal.Error() {
			t.Errorf("%q read as %q", refusal, got)
		}
	}
}
