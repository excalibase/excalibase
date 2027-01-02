package service

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/k8s"
)

const (
	crashedSentence = "Your app did not start: it keeps crashing. Check its logs."
	lateSentence    = "Your app did not become ready in time. Check its logs, or try again."
)

func reasonWithLog(t *testing.T, log string, cause error) string {
	t.Helper()
	app := sampleDeployApp()
	svc, deploys, kube := newDeployTestService(t, app)
	kube.LogTail = log
	kube.AppRolloutErr[rolloutKey(app, testDeployNamespace)] = cause
	returned, err := svc.DeployApp(context.Background(), app.ProjectID, app.ID, "dev-1")
	if err != nil {
		t.Fatal(err)
	}
	return waitForDeployStatus(t, deploys, returned.ID, apphost.DeployStatusFailed).FailureReason
}

func crashed() error {
	return fmt.Errorf("%w: app-web CrashLoopBackOff: back-off", k8s.ErrAppRollout)
}

func TestFailedDeploy_SaysWhatItsLogPointsAt(t *testing.T) {
	const (
		readOnly = "copy-ab12c: Error: EROFS: read-only file system, open '/app/env.js'"
		refused  = "copy-ab12c: Error: connect ECONNREFUSED 10.0.0.9:5432"
	)
	late := fmt.Errorf("%w: app-web did not become ready within 10m0s", k8s.ErrAppRollout)
	for name, tt := range map[string]struct {
		log     string
		cause   error
		base    string
		pointed string
	}{
		"writes into its own files": {readOnly, crashed(), crashedSentence, readOnly},
		"no database":               {refused, crashed(), crashedSentence, refused},
		"waits for its database":    {refused, late, lateSentence, refused},
		"nothing known in the log":  {"copy-ab12c: TypeError: SECRET_KEY is not set", crashed(), crashedSentence, ""},
		"no log":                    {"", crashed(), crashedSentence, ""},
	} {
		t.Run(name, func(t *testing.T) {
			want := strings.TrimSpace(tt.base + " " + apphost.LogHint(tt.pointed))
			if (tt.pointed != "") == (want == tt.base) {
				t.Fatalf("the hint for %q is %q", tt.pointed, want)
			}
			if got := reasonWithLog(t, tt.log, tt.cause); got != want {
				t.Errorf("got\n%s\nwant\n%s", got, want)
			}
		})
	}
}

// Out of memory and an image that cannot be pulled are known reasons: the log adds no guess to them.
func TestFailedDeploy_AKnownReasonStaysAlone(t *testing.T) {
	for cause, want := range map[string]string{
		"OOMKilled":        "Your app did not start: it ran out of memory. Raise its memory or reduce what it loads.",
		"ImagePullBackOff": "Your app did not start: its image could not be pulled. Check the image name and that it is public.",
	} {
		got := reasonWithLog(t, "copy-ab12c: connect ECONNREFUSED 10.0.0.9:5432", fmt.Errorf("%w: %s", k8s.ErrAppRollout, cause))
		if got != want {
			t.Errorf("%s: %s", cause, got)
		}
	}
}

func TestFailedDeploy_TheReasonNeverRepeatsTheLog(t *testing.T) {
	got := reasonWithLog(t, "copy-ab12c: connect ECONNREFUSED db.internal.example:5432 as shop-owner with not-a-real-password", crashed())
	if !strings.Contains(got, "a connection that failed") {
		t.Errorf("no hint in %q", got)
	}
	for _, part := range []string{"not-a-real-password", "shop-owner", "db.internal", "5432"} {
		if strings.Contains(got, part) {
			t.Errorf("%q is in %q", part, got)
		}
	}
}
