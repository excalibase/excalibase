package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/testutil/fakestore"
)

// silentCluster never says which name an app's copies carry.
type silentCluster struct {
	*k8s.MockClient
	asked []string
}

func (c *silentCluster) AppWorkloadName(ctx context.Context, _, appID, _ string) (string, error) {
	c.asked = append(c.asked, appID)
	<-ctx.Done()
	return "", ctx.Err()
}

// deployedAs is the name each app's only deploy carried.
type deployedAs struct {
	reapDeploys
	names map[string]string
}

func (d deployedAs) RanUnderOtherName(_, appID, name string) (bool, error) {
	was, deployed := d.names[appID]
	return deployed && was != name, nil
}

func (deployedAs) GetLatest(string, string) (*apphost.Deploy, error) { return nil, nil }

// A cluster that does not answer costs only a renamed app its address, and nobody else a moment of waiting.
func TestOnlyARenamedAppWaitsForTheClusterToShowItsAddress(t *testing.T) {
	deploys, cluster := deployedAs{names: map[string]string{}}, &silentCluster{MockClient: k8s.NewMockClient()}
	projects := fakestore.NewInstances()
	projects.Items[appTestProject] = &domain.DatabaseInstance{ProjectID: appTestProject, Namespace: "ns-1", Status: string(domain.StatusActive)}
	apps := newFakeAppStore()
	r := appRoutesOver(apps, service.NewAppDeployService(apps, deploys, cluster, projects, nil, k8s.AppRenderOptions{}))
	list := "/api/projects/" + appTestProject + "/apps/"
	create := func(name string) apphost.App {
		t.Helper()
		body := validAppBody()
		body["name"] = name
		w := doAppRequest(t, r, http.MethodPost, list, body)
		if w.Code != http.StatusCreated {
			t.Fatalf("create %s: %d %s", name, w.Code, w.Body.String())
		}
		return decodeApp(t, w)
	}
	shown := func() (map[string]string, time.Duration) {
		t.Helper()
		began := time.Now()
		w := doAppRequest(t, r, http.MethodGet, list, nil)
		took := time.Since(began)
		var listed []struct{ ID, URL string }
		if err := json.Unmarshal(w.Body.Bytes(), &listed); err != nil {
			t.Fatalf("%s (%v)", w.Body.String(), err)
		}
		out := map[string]string{}
		for _, app := range listed {
			out[app.ID] = app.URL
		}
		return out, took
	}
	same, other := create("same"), create("other")
	deploys.names[same.ID] = "same"
	sameURL, _ := testAppRoute.URL("same", appTestProject)
	otherURL, _ := testAppRoute.URL("other", appTestProject)

	got, took := shown() // one is deployed under its name, the other was never deployed
	if got[same.ID] != sameURL || got[other.ID] != otherURL || len(cluster.asked) != 0 || took >= restartsReadTimeout/2 {
		t.Errorf("nobody renamed: %v after %s, asked about %v", got, took, cluster.asked)
	}

	deploys.names[other.ID] = "its-name-before"
	got, took = shown()
	if got[same.ID] != sameURL {
		t.Errorf("the app never renamed is shown at %q", got[same.ID])
	}
	if url, listed := got[other.ID]; !listed || url != "" || !slices.Equal(cluster.asked, []string{other.ID}) {
		t.Errorf("the renamed app is shown at %q (listed %t), asked about %v", url, listed, cluster.asked)
	}
	if took < restartsReadTimeout/2 || took > 2*restartsReadTimeout {
		t.Errorf("the page took %s, want it within the limit of %s", took, restartsReadTimeout)
	}
}
