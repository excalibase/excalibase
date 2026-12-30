package service

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/domain"
)

const innerStoreFailure = `dial tcp 10.43.7.9:5432: connect: connection refused (platform-db-rw.excalibase.svc.cluster.local)`

type putBackFails struct{ *fakeAppStoreForDeploy }

func (s *putBackFails) Transition(p, id string, from []string, to string) (*apphost.App, error) {
	if to == apphost.StatusStopped {
		return nil, fmt.Errorf("begin transition: %s", innerStoreFailure)
	}
	return s.fakeAppStoreForDeploy.Transition(p, id, from, to)
}

// The stored reason of a refused resume still names the paused copies and the next step.
func TestAResumeOverThePlanStoresWhatToDoNext(t *testing.T) {
	f := newLifecycleFixture(t, apphost.StatusStopped)
	runs := captureLifecycleRuns(f)
	f.kube.PausedReplicas = 3
	f.svc.SetPlanTiers(fixedPlan{tier: domain.Free})
	if _, err := f.svc.ResumeAppInBackground(context.Background(), f.app.ProjectID, f.app.ID, "dev"); err != nil {
		t.Fatal(err)
	}
	(*runs)[0]()
	got := f.stored().LifecycleFailure.Reason
	for _, want := range []string{"allows at most 1", "paused with 3", "scale it down to 1", "redeploy"} {
		if !strings.Contains(got, want) {
			t.Errorf("reason %q lost %q", got, want)
		}
	}
}

// The waiting caller and the stored reason read the same words, also when the app cannot be put back.
func TestAResumeThatCannotBePutBackWordsTheAnswerLikeTheStoredReason(t *testing.T) {
	f := newLifecycleFixture(t, apphost.StatusStopped)
	f.kube.PausedReplicas = 3
	f.svc.SetPlanTiers(fixedPlan{tier: domain.Free})
	f.svc.apps = &putBackFails{fakeAppStoreForDeploy: f.apps}

	_, err := f.svc.ResumeApp(context.Background(), f.app.ProjectID, f.app.ID, "dev")

	if !errors.Is(err, ErrAppOverPlan) || !strings.Contains(err.Error(), "10.43") {
		t.Fatalf("want the refusal joined with the store's failure, got %v", err)
	}
	words, ok := CustomerWords(err)
	stored := f.stored().LifecycleFailure.Reason
	if !ok || words != stored || strings.Contains(words, "10.43") {
		t.Errorf("answer %q (%v), stored %q", words, ok, stored)
	}
}

// An error nobody worded, also an empty one, has no words for the customer.
func TestCustomerWordsHasNoneForAnErrorNobodyWorded(t *testing.T) {
	for _, err := range []error{errors.New(""), errors.New(innerStoreFailure), errors.Join(errors.New("a"), errors.New("b"))} {
		if words, ok := CustomerWords(err); ok {
			t.Errorf("%q was worded %q", err, words)
		}
	}
}
