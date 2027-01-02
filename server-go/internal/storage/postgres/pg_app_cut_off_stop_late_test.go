//go:build integration

package postgres

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/k8s"
)

// An app whose record cannot be read holds up no other app.
func TestCutOffStop_ARecordThatCannotBeReadHoldsUpNobodyElse(t *testing.T) {
	r := newCutRig(t, "cn1", "waiting")
	r.lose(t, r.creditStop)
	if _, err := r.store.seed().Exec(`INSERT INTO apps SELECT (jsonb_populate_record(a, jsonb_build_object('id', 'app-bad', 'name', 'bad',
		'updated_at', now() - interval '1 hour', 'doc', a.doc || '{"id":"app-bad","name":"bad","replicas":"two"}'))).* FROM apps a WHERE a.id = $1`, cutApp); err != nil {
		t.Fatal(err)
	}
	finish(r.workload.apps)
	r.is(t, "beside a record that cannot be read", apphost.StatusStopped, apphost.StopByCredit)
}

// lateCluster holds the first server at one call until it is let go.
type lateCluster struct {
	*k8s.MockClient
	hit, letGo chan struct{}
}

func (c lateCluster) WaitForAppPodsGone(ctx context.Context, ns, id string, limit time.Duration) error {
	close(c.hit)
	<-c.letGo
	return c.MockClient.WaitForAppPodsGone(ctx, ns, id, limit)
}

// lateStore holds the first server right after it wrote that the stop has begun, before it asks the cluster.
type lateStore struct {
	*apphost.PostgresAppStore
	hit, letGo chan struct{}
}

func (s lateStore) Stop(project, id string, from []string, by apphost.StoppedBy) (*apphost.App, error) {
	app, err := s.PostgresAppStore.Stop(project, id, from, by)
	close(s.hit)
	<-s.letGo
	return app, err
}

// The first server lives, but its session with our database was cut and its lease with it. Another one ends the stop and
// new credit starts the app. What the first one still had to do is not done to the app that runs again.
func TestCutOffStop_AServerThatLostItsLeaseStopsNothingLater(t *testing.T) {
	for at, person := range map[string]string{"before it asks the cluster": "co1", "while it waits": "co2"} {
		t.Run(at, func(t *testing.T) {
			r := newCutRig(t, person, "")
			hit, letGo := make(chan struct{}), make(chan struct{})
			store := openOn(t, r.dsn, "first")
			first := r.server(t, store, lateCluster{MockClient: r.kube, hit: hit, letGo: letGo})
			if at == "before it asks the cluster" {
				first = r.serverOn(t, store, lateStore{apphost.NewPostgresAppStore(store.db), hit, letGo}, r.kube)
			}
			ended := make(chan struct{})
			go func() { defer close(ended); r.creditStop(first) }()
			<-hit
			r.end(t)
			finish(r.workload.apps)
			r.is(t, "another server ended it", apphost.StatusStopped, apphost.StopByCredit)
			r.creditIsBack(t)
			r.wantApp(t, apphost.StatusRunning, 0)
			before := len(r.kube.Calls)
			close(letGo)
			<-ended
			if late := r.kube.Calls[before:]; slices.Contains(late, "PauseAppWorkload:org-"+person+"-"+r.project+"/"+cutApp) {
				t.Errorf("the late server stopped the copies of an app that runs: %v", late)
			}
			app, err := apphost.NewPostgresAppStore(r.store.db).Get(r.project, cutApp)
			if err != nil || app.Status != apphost.StatusRunning || app.LifecycleFailure != nil {
				t.Errorf("the app that runs is %+v %v, its failure %+v", app.Status, err, app.LifecycleFailure)
			}
		})
	}
}
