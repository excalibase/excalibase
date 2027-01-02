//go:build integration

package postgres

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/creditzero"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/service"
)

const cutApp = "app-cut"

// cutCluster is the cluster as one server sees it: the call named at never returns, as when the server is lost in it.
type cutCluster struct {
	*k8s.MockClient
	at   string
	hit  chan struct{}
	once sync.Once
}

func (c *cutCluster) hang(here string) {
	if c.at == here {
		c.once.Do(func() { close(c.hit) })
		select {}
	}
}

func (c *cutCluster) PauseAppWorkload(ctx context.Context, ns, id string) error {
	c.hang("asked")
	return c.MockClient.PauseAppWorkload(ctx, ns, id)
}

func (c *cutCluster) WaitForAppPodsGone(ctx context.Context, ns, id string, limit time.Duration) error {
	err := c.MockClient.WaitForAppPodsGone(ctx, ns, id, limit)
	c.hang("waiting")
	return err
}

// cutRig is two servers with leases of their own on one Postgres and one cluster. The rig's own server is the second.
type cutRig struct {
	*lifecycleRig
	project string
	row     creditzero.Paused
	first   *service.AppDeployService
	cluster *cutCluster
	dsn     string
}

func (r *cutRig) server(t *testing.T, store *Store, cluster service.AppRuntime) *service.AppDeployService {
	t.Helper()
	return r.serverOn(t, store, apphost.NewPostgresAppStore(store.db), cluster)
}

func (r *cutRig) serverOn(t *testing.T, store *Store, appStore apphost.Store, cluster service.AppRuntime) *service.AppDeployService {
	t.Helper()
	apps := service.NewAppDeployService(appStore, apphost.NewPostgresDeployStore(store.db), cluster, store, nil, k8s.AppRenderOptions{})
	apps.SetPlanTiers(zeroPlan{})
	apps.SetNamespaceQuotaTiers(zeroTiers{})
	apps.SetOperationClaimer(service.NewAdvisoryOperationClaimer(store.LifecycleLock))
	return apps
}

func openOn(t *testing.T, dsn, name string) *Store {
	t.Helper()
	sep := "?"
	if strings.Contains(dsn, "?") {
		sep = "&"
	}
	store, err := New(dsn + sep + "application_name=" + name)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { go store.Close() }) // a lost server's calls never return
	store.SetPlanBudget(zeroGate())
	return store
}

func newCutRig(t *testing.T, person, at string) *cutRig {
	t.Helper()
	dsn := platformTemplate.Database(t)
	store := openOn(t, dsn, "second")
	org := creditPerson(t, store, person)
	fund(t, store, org, 5)
	kube := k8s.NewMockClient()
	kube.PausedReplicas = 1
	kube.Capacity = k8s.ClusterCapacity{AllocatableCPUMilli: 64000, AllocatableMemBytes: 256 << 30,
		Nodes: []k8s.NodeCapacity{{Name: "n1", AllocatableCPUMilli: 64000, AllocatableMemBytes: 256 << 30}}}
	r := &cutRig{lifecycleRig: &lifecycleRig{store: store, org: org, kube: kube, zero: NewCreditZeroStore(store)}, project: "proj-" + person, dsn: dsn}
	r.workload = serviceWorkloads{apps: r.server(t, store, kube)}
	r.cluster = &cutCluster{MockClient: kube, at: at, hit: make(chan struct{})}
	r.first = r.server(t, openOn(t, dsn, "first"), r.cluster)
	newDatabase(t, store, r.project, org)
	r.app(t, r.project, cutApp)
	r.outOfCreditPastGrace(t)
	r.row = creditzero.Paused{Kind: creditzero.KindApp, ProjectID: r.project, ServiceID: cutApp, Name: cutApp}
	return r
}

// lose begins do on the first server and, once it hangs, ends that server's sessions, and its leases with them.
func (r *cutRig) lose(t *testing.T, do func(*service.AppDeployService)) {
	t.Helper()
	r.begin(t, do)
	r.end(t)
}

func (r *cutRig) begin(t *testing.T, do func(*service.AppDeployService)) {
	t.Helper()
	go do(r.first)
	select {
	case <-r.cluster.hit:
	case <-time.After(20 * time.Second):
		t.Fatal("the first server never came to the cut")
	}
}

func (r *cutRig) end(t *testing.T) {
	t.Helper()
	if _, err := r.store.seed().Exec(`SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE application_name = 'first' AND datname = current_database()`); err != nil {
		t.Fatal(err)
	}
	time.Sleep(200 * time.Millisecond)
}

func (r *cutRig) creditStop(apps *service.AppDeployService) {
	_, _ = apps.PauseAppForCredit(context.Background(), r.project, cutApp, func() error {
		err := r.zero.RecordPause(context.Background(), r.org, r.row)
		if r.cluster.at == "noted" {
			close(r.cluster.hit)
			select {}
		}
		return err
	})
}

// finish is what another server does by itself.
func finish(apps *service.AppDeployService) { apps.FinishCutOffStops(context.Background()) }

func (r *cutRig) is(t *testing.T, when, status string, by apphost.StoppedBy) {
	t.Helper()
	app, err := apphost.NewPostgresAppStore(r.store.db).Get(r.project, cutApp)
	if err != nil || app == nil {
		t.Fatalf("%s: %v %v", when, app, err)
	}
	if app.Status != status || app.StoppedBy != by {
		t.Errorf("%s: the app is %s, stopped by %q; want %s, %q", when, app.Status, app.StoppedBy, status, by)
	}
}

// creditIsBack is new credit and the next pass.
func (r *cutRig) creditIsBack(t *testing.T) {
	t.Helper()
	fund(t, r.store, r.org, 5)
	r.pass(t)
}

func (r *cutRig) wantApp(t *testing.T, status string, rows int) {
	t.Helper()
	if got := r.appStatus(t, r.project, cutApp); got != status {
		t.Errorf("with new credit the app is %s, want %s", got, status)
	}
	if left := r.rows(t); len(left) != rows {
		t.Errorf("%d notes are left, want %d: %+v", len(left), rows, left)
	}
}

func (r *cutRig) pass(t *testing.T) {
	t.Helper()
	if err := zeroEnforcer(r.store, r.workload, zeroGate()).Pass(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestCutOffStop_AStopThatLostItsServerIsFinishedAndNewCreditStartsTheApp(t *testing.T) {
	for at, person := range map[string]string{"noted": "ca1", "asked": "ca2", "waiting": "ca3"} {
		t.Run(at, func(t *testing.T) {
			r := newCutRig(t, person, at)
			r.lose(t, r.creditStop)
			finish(r.workload.apps)
			if at == "noted" {
				r.is(t, "the stop never began", apphost.StatusRunning, "")
			} else {
				r.is(t, "another server looked", apphost.StatusStopped, apphost.StopByCredit)
				r.pass(t)
				r.is(t, "still without credit", apphost.StatusStopped, apphost.StopByCredit)
			}
			r.creditIsBack(t)
			r.wantApp(t, apphost.StatusRunning, 0)
		})
	}
}

func TestCutOffStop_TheServerEndsRightAfterTheStop(t *testing.T) {
	r := newCutRig(t, "cb1", "")
	r.creditStop(r.first)
	r.end(t)
	finish(r.workload.apps)
	r.is(t, "the stop was through", apphost.StatusStopped, apphost.StopByCredit)
	r.creditIsBack(t)
	r.wantApp(t, apphost.StatusRunning, 0)
}

func TestCutOffStop_CreditComesBackBeforeTheStopIsFinished(t *testing.T) {
	r := newCutRig(t, "cc1", "waiting")
	r.lose(t, r.creditStop)
	r.creditIsBack(t)
	r.wantApp(t, apphost.StatusPausing, 1)
	finish(r.workload.apps)
	r.pass(t)
	r.wantApp(t, apphost.StatusRunning, 0)
}

func TestCutOffStop_AStopThatIsAliveIsLeftToItsServer(t *testing.T) {
	r := newCutRig(t, "cd1", "waiting")
	r.begin(t, r.creditStop)
	calls, began := len(r.kube.Calls), time.Now()
	finish(r.workload.apps)
	if took := time.Since(began); took > 2*time.Second || len(r.kube.Calls) != calls {
		t.Errorf("it took %s and asked the cluster: %v", took, r.kube.Calls[calls:])
	}
	r.is(t, "its server is at it", apphost.StatusPausing, apphost.StopByCredit)
}

func TestCutOffStop_TwoServersFinishAtOnce(t *testing.T) {
	r := newCutRig(t, "ce1", "waiting")
	third := r.server(t, openOn(t, r.dsn, "third"), r.kube)
	r.lose(t, r.creditStop)
	for range 20 {
		if _, err := r.store.seed().Exec(`UPDATE apps SET status = 'PAUSING', doc = doc || '{"status":"PAUSING","stoppedBy":"credit"}' WHERE id = $1`, cutApp); err != nil {
			t.Fatal(err)
		}
		var both sync.WaitGroup
		for _, apps := range []*service.AppDeployService{r.workload.apps, third} {
			both.Add(1)
			go func() { defer both.Done(); finish(apps) }()
		}
		both.Wait()
		r.is(t, "both looked", apphost.StatusStopped, apphost.StopByCredit)
	}
	r.creditIsBack(t)
	r.wantApp(t, apphost.StatusRunning, 0)
}

func TestCutOffStop_InAProjectThatIsBeingDeletedItIsStoppedAndNeverStarted(t *testing.T) {
	for status, person := range map[string]string{string(domain.StatusPendingDeletion): "cf1", string(domain.StatusDeleting): "cf2"} {
		t.Run(status, func(t *testing.T) {
			r := newCutRig(t, person, "waiting")
			r.lose(t, r.creditStop)
			if _, err := r.store.seed().Exec(`UPDATE database_instances SET status = $2 WHERE project_id = $1`, r.project, status); err != nil {
				t.Fatal(err)
			}
			finish(r.workload.apps)
			r.is(t, "the project goes", apphost.StatusStopped, apphost.StopByCredit)
			r.creditIsBack(t)
			r.is(t, "credit is back, the project goes", apphost.StatusStopped, apphost.StopByCredit)
		})
	}
}

func TestCutOffStop_AProjectWithoutANamespaceHasNothingToStop(t *testing.T) {
	r := newCutRig(t, "cg1", "waiting")
	r.lose(t, r.creditStop)
	if _, err := r.store.seed().Exec(`UPDATE database_instances SET namespace = '' WHERE project_id = $1`, r.project); err != nil {
		t.Fatal(err)
	}
	finish(r.workload.apps)
	r.is(t, "nothing of it can run", apphost.StatusStopped, apphost.StopByCredit)
}

// A person pauses the app themselves, before or after the other server looked: new credit does not start it.
func TestCutOffStop_APersonsOwnPauseIsNotUndoneByNewCredit(t *testing.T) {
	ctx := context.Background()
	pause := func(t *testing.T, r *cutRig) {
		t.Helper()
		if _, err := r.workload.apps.PauseApp(ctx, r.project, cutApp); err != nil {
			t.Fatal(err)
		}
	}
	for name, person := range map[string]string{"before": "ch1", "after": "ch2"} {
		t.Run(name, func(t *testing.T) {
			r := newCutRig(t, person, "waiting")
			r.lose(t, r.creditStop)
			if name == "before" {
				pause(t, r)
			}
			finish(r.workload.apps)
			if name == "after" {
				pause(t, r)
			}
			r.creditIsBack(t)
			r.is(t, "credit is back", apphost.StatusStopped, apphost.StopByOwner)
		})
	}
	t.Run("their own pause was cut off", func(t *testing.T) {
		r := newCutRig(t, "ch3", "asked")
		r.lose(t, func(apps *service.AppDeployService) { _, _ = apps.PauseApp(ctx, r.project, cutApp) })
		finish(r.workload.apps)
		r.is(t, "finished in their name", apphost.StatusStopped, apphost.StopByOwner)
		r.creditIsBack(t)
		r.is(t, "credit is back", apphost.StatusStopped, apphost.StopByOwner)
	})
}

func TestCutOffStop_ACutOffSuspensionKeepsItsName(t *testing.T) {
	r := newCutRig(t, "ci1", "waiting")
	r.lose(t, func(apps *service.AppDeployService) { _, _ = apps.StopApp(context.Background(), r.project, cutApp) })
	finish(r.workload.apps)
	r.creditIsBack(t)
	r.is(t, "credit is back", apphost.StatusStopped, apphost.StopBySuspension)
}

// Copies that do not go are never called stopped.
func TestCutOffStop_CopiesThatStayKeepTheAppPausing(t *testing.T) {
	r := newCutRig(t, "cj1", "waiting")
	r.lose(t, r.creditStop)
	r.kube.AppPodsGoneErr = errors.New("a copy still runs")
	finish(r.workload.apps)
	r.is(t, "a copy still runs", apphost.StatusPausing, apphost.StopByCredit)
	r.kube.AppPodsGoneErr = nil
	finish(r.workload.apps)
	r.is(t, "it went", apphost.StatusStopped, apphost.StopByCredit)
}

// A person starts the app again with a click once the stop is finished.
func TestCutOffStop_AClickOnStartWorksAgain(t *testing.T) {
	r := newCutRig(t, "ck1", "waiting")
	r.lose(t, r.creditStop)
	fund(t, r.store, r.org, 5)
	finish(r.workload.apps)
	if _, err := r.workload.apps.ResumeApp(context.Background(), r.project, cutApp, "owner"); err != nil {
		t.Errorf("the click on start: %v", err)
	}
	r.is(t, "after the click", apphost.StatusRunning, "")
}

// Three servers meet many cut-off stops at once: each ends in its own name, and no running app is touched.
func TestCutOffStop_ThreeServersEndACrowdAndTouchNoRunningApp(t *testing.T) {
	r := newCutRig(t, "cm1", "waiting")
	r.lose(t, r.creditStop)
	if _, err := r.store.seed().Exec(`INSERT INTO apps SELECT (jsonb_populate_record(a, jsonb_build_object('id', 'app-c'||i, 'name', 'c'||i, 'status', s,
		'doc', a.doc || jsonb_build_object('id', 'app-c'||i, 'name', 'c'||i, 'status', s)))).*
		FROM apps a, generate_series(1, 200) i, LATERAL (SELECT CASE WHEN i <= 40 THEN 'PAUSING' ELSE 'ACTIVE' END AS s) x WHERE a.id = $1`, cutApp); err != nil {
		t.Fatal(err)
	}
	var all sync.WaitGroup
	for _, apps := range []*service.AppDeployService{r.workload.apps, r.server(t, openOn(t, r.dsn, "third"), r.kube), r.server(t, openOn(t, r.dsn, "fourth"), r.kube)} {
		all.Add(1)
		go func() { defer all.Done(); finish(apps) }()
	}
	all.Wait()
	var ended, running int
	if err := r.store.seed().QueryRow(`SELECT count(*) FILTER (WHERE status = 'PAUSED' AND doc->>'stoppedBy' = 'credit'), count(*) FILTER (WHERE status = 'ACTIVE') FROM apps`).Scan(&ended, &running); err != nil {
		t.Fatal(err)
	}
	if ended != 41 || running != 160 {
		t.Errorf("%d stops ended and %d apps run, want 41 and 160", ended, running)
	}
}

// A stop that never ends is looked at again and again. It leaves the organisation out of the credit check for half an
// hour from when it began, and a look does not begin it anew.
func TestCutOffStop_ALookDoesNotMakeItYoungAgain(t *testing.T) {
	for name, fails := range map[string]func(*k8s.MockClient){
		"its copy never goes":          func(kube *k8s.MockClient) { kube.AppPodsGoneErr = errors.New("a copy still runs") },
		"the cluster refuses the stop": func(kube *k8s.MockClient) { kube.AppPauseErr = errors.New("no answer") },
	} {
		t.Run(name, func(t *testing.T) {
			r := newCutRig(t, "no1", "waiting")
			r.aged(t)
			r.lose(t, r.creditStop)
			r.holdsUp(t, "a stop that just began, of an app nobody touched for long", true)
			r.aged(t)
			fails(r.kube)
			finish(r.workload.apps)
			r.is(t, "after a look", apphost.StatusPausing, apphost.StopByCredit)
			r.holdsUp(t, "after a look at an old stop", false)
			r.kube.AppPodsGoneErr, r.kube.AppPauseErr = nil, nil
			finish(r.workload.apps)
			r.is(t, "once the cluster does it", apphost.StatusStopped, apphost.StopByCredit)
		})
	}
}

func (r *cutRig) aged(t *testing.T) {
	t.Helper()
	if _, err := r.store.seed().Exec(`UPDATE apps SET updated_at = now() - interval '31 minutes' WHERE id = $1`, cutApp); err != nil {
		t.Fatal(err)
	}
}

func (r *cutRig) holdsUp(t *testing.T, when string, want bool) {
	t.Helper()
	if held, err := r.zero.Holdings(context.Background(), r.org); err != nil || held.Transitioning != want {
		t.Errorf("%s: it holds up the credit check %t %v, want %t", when, held.Transitioning, err, want)
	}
}
