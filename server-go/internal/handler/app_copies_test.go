package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/k8s"
)

// A changed number of copies is stored at once and runs from the next deploy;
// the answers say so, with the running number beside the wanted one.

type copiesReader struct {
	fakeRestarts
	copies map[string]k8s.AppCopies
}

func (c copiesReader) AppCopies(_ context.Context, _, appID string) (k8s.AppCopies, error) {
	return c.copies[appID], nil
}

type copiesView struct {
	Replicas        int  `json:"replicas"`
	RunningReplicas *int `json:"runningReplicas"`
	AtNextDeploy    bool `json:"replicasApplyAtNextDeploy"`
}

func copiesOf(t *testing.T, body []byte) copiesView {
	t.Helper()
	var view copiesView
	if err := json.Unmarshal(body, &view); err != nil {
		t.Fatalf("answer = %s: %v", body, err)
	}
	return view
}

func TestAChangedNumberOfCopiesSaysItAppliesAtTheNextDeploy(t *testing.T) {
	reader := copiesReader{copies: map[string]k8s.AppCopies{}}
	r, _ := restartsRouter(t, reader)
	created := createAppForTest(t, r)
	one := 1
	reader.copies[created.ID] = k8s.AppCopies{Running: &one, Deployed: &one}
	path := "/api/projects/" + appTestProject + "/apps/" + created.ID + "/"

	before := copiesOf(t, doAppRequest(t, r, http.MethodGet, path, nil).Body.Bytes())
	if before.AtNextDeploy || before.RunningReplicas == nil || *before.RunningReplicas != 1 {
		t.Fatalf("before the change = %+v", before)
	}

	w := doAppRequest(t, r, http.MethodPatch, path, map[string]any{"replicas": 2})
	changed := copiesOf(t, w.Body.Bytes())
	if w.Code != http.StatusOK || changed.Replicas != 2 || !changed.AtNextDeploy || changed.RunningReplicas == nil || *changed.RunningReplicas != 1 {
		t.Fatalf("patch = %d %+v", w.Code, changed)
	}
	if read := copiesOf(t, doAppRequest(t, r, http.MethodGet, path, nil).Body.Bytes()); !read.AtNextDeploy {
		t.Fatalf("a later read = %+v", read)
	}
}

func TestAnAppNeverDeployedClaimsNoPendingCopies(t *testing.T) {
	r, _ := restartsRouter(t, copiesReader{})
	created := createAppForTest(t, r)
	view := copiesOf(t, doAppRequest(t, r, http.MethodGet, "/api/projects/"+appTestProject+"/apps/"+created.ID+"/", nil).Body.Bytes())
	if view.AtNextDeploy || view.RunningReplicas != nil {
		t.Fatalf("view = %+v", view)
	}
}
