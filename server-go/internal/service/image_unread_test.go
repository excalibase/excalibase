package service

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/imagedigest"
)

// EXC-1386: a deploy that fails because the image could not be read says why, naming no inner place.
func TestAFailedImageReadSaysWhyWithoutInnerNames(t *testing.T) {
	const inner = "registry.excalibase.internal"
	for cause, want := range map[error]string{
		imagedigest.ErrUnavailable:   "the image registry did not answer",
		imagedigest.ErrDenied:        "refused access",
		imagedigest.ErrNotFound:      "no longer in its registry",
		imagedigest.ErrRateLimited:   "limiting requests",
		imagedigest.ErrNotPublic:     "not a public address",
		errors.New("10.43.0.51 eof"): "could not be read",
	} {
		app := sampleDeployApp()
		svc, deploys, _ := newDeployTestService(t, app)
		svc.SetImageVolumes(&fakeVolumeReader{err: fmt.Errorf("%w: %s", cause, inner)})

		returned, err := svc.DeployApp(context.Background(), app.ProjectID, app.ID, "dev-1")
		if err != nil {
			t.Fatalf("DeployApp: %v", err)
		}
		got := deploys.getByID(returned.ID).FailureReason
		if !strings.HasPrefix(got, "Your app did not start: ") || !strings.Contains(got, want) {
			t.Errorf("%v: reason %q, want %q", cause, got, want)
		}
		if strings.Contains(got, inner) || strings.Contains(got, "10.43.") || strings.Contains(got, "sha256") {
			t.Errorf("%v: reason %q names an inner place", cause, got)
		}
	}
}
