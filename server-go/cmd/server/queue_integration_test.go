//go:build integration

package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/fake"
	clienttesting "k8s.io/client-go/testing"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/duework"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/natsauth"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/excalibase/provisioning-poc/internal/storage/postgres"
	"github.com/excalibase/provisioning-poc/internal/testutil/containerstart"
	"github.com/excalibase/provisioning-poc/internal/testutil/pgstore"
	"github.com/excalibase/provisioning-poc/internal/testutil/testimages"
)

// queueRig is the platform's database, a cluster and the alerts of staff, on which servers start with no switch set.
type queueRig struct {
	t       *testing.T
	store   *postgres.Store
	alerts  *service.AlertingService
	cluster *fake.Clientset
	kube    *k8s.Client
	gate    *duework.Gate
	cfg     config.AppConfig
}

func newQueueRig(t *testing.T) *queueRig {
	r := &queueRig{t: t, store: pgstore.New(t), alerts: service.NewAlertingService(t.TempDir()), cluster: fake.NewSimpleClientset(),
		cfg: config.AppConfig{PodNamespace: "ours", DueWorkEnabled: false}}
	r.alerts.SetStore(r.store)
	r.cluster.PrependReactor("*", "configmaps", aTryWritesNothing)
	r.kube = k8s.NewClientFromInterfaces(r.cluster, dynamicfake.NewSimpleDynamicClient(runtime.NewScheme()))
	r.gate = queueGate(r.cfg, r.store, r.kube)
	return r
}

// aTryWritesNothing is what the fake cluster does not know of a dry run.
func aTryWritesNothing(action clienttesting.Action) (bool, runtime.Object, error) {
	switch a := action.(type) {
	case clienttesting.CreateActionImpl:
		return len(a.CreateOptions.DryRun) > 0, nil, nil
	case clienttesting.UpdateActionImpl:
		return len(a.UpdateOptions.DryRun) > 0, nil, nil
	}
	return false, nil, nil
}

func (r *queueRig) lease() service.ProjectOperationClaimer {
	return service.NewAdvisoryOperationClaimer(r.store.LifecycleLock)
}

func (r *queueRig) server() (*handlerDeps, func()) {
	deps := &handlerDeps{alerts: r.alerts}
	return deps, startQueue(r.cfg, r.store, queueParts{claimer: openJobClaimer(r.lease(), r.store, r.gate), kube: r.kube,
		provSvc: newProvisioningService(r.store, provisioner.NewFactory(), r.kube), deps: deps})
}

func (r *queueRig) until(what string, ok func() bool) {
	r.t.Helper()
	for range 200 {
		if ok() {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	r.t.Fatalf("not seen in 10 s: %s", what)
}

func (r *queueRig) must(err error) {
	r.t.Helper()
	if err != nil {
		r.t.Fatal(err)
	}
}

// openAlerts are the alerts staff have now.
func (r *queueRig) openAlerts() string {
	metrics, err := r.alerts.OpenPlatformMetrics(r.t.Context())
	return fmt.Sprint(metrics, err)
}

// holdsBesideADelete: staff hold a job while a delete of today's way is at the project, and read that something still runs.
func (r *queueRig) holdsBesideADelete(staff queueStaff) {
	r.t.Helper()
	release, _, err := staff.lease.Claim(r.t.Context(), "p1", service.OperationDeletion)
	r.must(err)
	for _, busy := range []bool{true, false} {
		if found, running, err := staff.HoldRoute(r.t.Context(), "p1"); !found || running != busy || err != nil {
			r.t.Errorf("held: %v, still running %v, want %v, %v", found, running, busy, err)
		}
		if busy {
			release()
		}
	}
}

// The real start, with no switch set and no kind on the queue: two servers, one note. The note is lost, staff are told once,
// nothing may be removed, staff look and let it go on.
func TestTheQueueRunsOnEveryServer(t *testing.T) {
	ctx, r := t.Context(), newQueueRig(t)
	deps, stop := r.server()
	if deps.adminQueueHandler == nil {
		t.Fatal("no page")
	}
	notes := r.cluster.CoreV1().ConfigMaps("ours")
	r.until("the note", func() bool { _, err := notes.Get(ctx, k8s.QueueNoteName, metav1.GetOptions{}); return err == nil })
	r.must(r.gate.Click(ctx, r.store.DB(), func(tx *sql.Tx) error {
		_, err := postgres.StartRouteTx(ctx, tx, storage.RouteJob{ProjectID: "p1", OrgID: "o", Route: "a kind of a newer server", Steps: []string{"one"}})
		return err
	}))
	stop()
	r.must(notes.Delete(ctx, k8s.QueueNoteName, metav1.DeleteOptions{}))
	for range 2 {
		_, stop := r.server()
		defer stop()
	}
	r.until("staff are told", func() bool { return r.openAlerts() == "map[queue.older:true] <nil>" })
	staff := queueStaff{Store: r.store, gate: r.gate, lease: r.lease()}
	r.holdsBesideADelete(staff)
	_, err := staff.StartRoute(ctx, "p1")
	r.must(err)
	var seen storage.Queue
	r.until("the stop", func() bool { seen, _ = staff.RouteQueue(ctx); return seen.StoppedAt != nil })
	if _, _, err := openJobClaimer(r.lease(), r.store, r.gate).Claim(ctx, "p1", service.OperationDeletion); !errors.Is(err, service.ErrPlatformDatabaseOlder) {
		t.Errorf("a delete meanwhile: %v", err)
	}
	if ok, err := staff.Accept(ctx, seen.Before); !ok || err != nil || seen.Before.Jobs != 1 {
		t.Fatalf("accept of %+v: %v, %v", seen.Before, ok, err)
	}
	if older, err := r.gate.Older(ctx); older || err != nil {
		t.Errorf("after the yes: older %v, %v", older, err)
	}
	if q, err := staff.RouteQueue(ctx); err != nil || q.Open != 1 || q.Jobs[0].Deaths != 0 {
		t.Errorf("the job of a newer server was touched: %+v, %v", q.Jobs, err)
	}
}

// A server that stops ends the step it is at first: until then it has the project's lease, and its database is still open.
func TestTheStopWaitsForTheStepUnderWay(t *testing.T) {
	ctx, store := t.Context(), pgstore.New(t)
	gate := queueGate(config.AppConfig{ProvisionerMode: singleHostMode, StoragePath: t.TempDir()}, store, nil)
	began, returned, ended := make(chan struct{}), make(chan struct{}), make(chan struct{})
	slow := duework.Route{Name: "slow", Steps: []duework.Step{{Name: "one", Do: func(step context.Context, _ *storage.RouteJob) error {
		close(began)
		<-step.Done()
		select {
		case <-returned:
			t.Error("the stop returned while a step was still at work")
		case <-time.After(300 * time.Millisecond): // the step's last words
		}
		close(ended)
		return step.Err()
	}}}}
	claimer := openJobClaimer(service.NewAdvisoryOperationClaimer(store.LifecycleLock), store, gate)
	lane, stop := startRoutes(claimer, store, gate, map[string]duework.Route{"slow": slow}, nil, func(context.Context, string) (bool, error) { return false, nil })
	if err := gate.Click(ctx, store.DB(), func(tx *sql.Tx) error {
		_, err := postgres.StartRouteTx(ctx, tx, storage.RouteJob{ProjectID: "p1", OrgID: "o", Route: "slow", Steps: []string{"one"}})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	lane.Wake("p1")
	select {
	case <-began:
	case <-time.After(30 * time.Second):
		t.Fatal("the step never began")
	}
	stop()
	close(returned)
	select {
	case <-ended:
	case <-time.After(30 * time.Second):
		t.Fatal("the step never ended")
	}
}

// busUsers are our server and a customer's watcher with the rights we hand out, as the bus reads them.
func busUsers(t *testing.T) string {
	t.Helper()
	quoted := func(subjects []string) string { return `["` + strings.Join(subjects, `", "`) + `"]` }
	users := ""
	for _, who := range []string{natsauth.PrincipalProvisioning, natsauth.TenantWatcherPrincipal("alpha")} {
		perms, err := natsauth.PermissionsFor(who, "CDC")
		if err != nil {
			t.Fatal(err)
		}
		users += fmt.Sprintf("{user: %q, password: pw, permissions: {publish: {allow: %s}, subscribe: {allow: %s}}}\n", who, quoted(perms.Publish), quoted(perms.Subscribe))
	}
	return users
}

// startBus starts a real bus with these users and answers its address.
func startBus(t *testing.T, users string) string {
	t.Helper()
	ctx := context.Background()
	bus, err := containerstart.Start(ctx, func() (testcontainers.Container, error) {
		return testcontainers.GenericContainer(ctx, testcontainers.GenericContainerRequest{Started: true, ContainerRequest: testcontainers.ContainerRequest{
			Image: testimages.NATS210Alpine, ExposedPorts: []string{"4222/tcp"}, Cmd: []string{"-c", "/etc/nats.conf"},
			Files:      []testcontainers.ContainerFile{{Reader: strings.NewReader("port: 4222\nauthorization { users = [\n" + users + "] }\n"), ContainerFilePath: "/etc/nats.conf", FileMode: 0o644}},
			WaitingFor: wait.ForLog("Server is ready").WithStartupTimeout(60 * time.Second),
		}})
	}, containerstart.Terminate)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = bus.Terminate(ctx) })
	url, err := bus.PortEndpoint(ctx, "4222/tcp", "nats")
	if err != nil {
		t.Fatal(err)
	}
	return url
}

// onTheBus is one of our servers on it.
func onTheBus(t *testing.T, url string) *service.PolicyChangePublisher {
	t.Helper()
	opts, err := natsauth.ClientOptions(natsauth.PrincipalProvisioning, "pw", "CDC")
	if err != nil {
		t.Fatal(err)
	}
	p, err := service.NewPolicyChangePublisher(url, opts...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(p.Close)
	return p
}

// firstHeard rings until something is heard, or for five seconds.
func firstHeard(ring func(), heard chan string) string {
	for end := time.Now().Add(5 * time.Second); time.Now().Before(end); {
		ring()
		select {
		case project := <-heard:
			return project
		case <-time.After(50 * time.Millisecond):
		}
	}
	return ""
}

// The real bus with the rights we hand out: one server rings, another one hears it; a customer's watcher can do neither.
func TestTheServerMayPublishAndHearWorkChanged(t *testing.T) {
	url := startBus(t, busUsers(t))
	heard := make(chan string, 200)
	a, b := onTheBus(t, url), onTheBus(t, url)
	if err := b.HearWork(func(project string) { heard <- project }); err != nil {
		t.Fatal(err)
	}
	customer, err := nats.Connect(url, nats.UserInfo(natsauth.TenantWatcherPrincipal("alpha"), "pw"), nats.ErrorHandler(func(*nats.Conn, *nats.Subscription, error) {}))
	if err != nil {
		t.Fatal(err)
	}
	defer customer.Close()
	spied, _ := customer.SubscribeSync("work.changed")
	_ = customer.Publish("work.changed", []byte("from-a-customer"))
	_ = customer.Flush()
	a.RingWork("not a project id!")
	if project := firstHeard(func() { a.RingWork("p1") }, heard); project != "p1" {
		t.Errorf("the other server heard %q", project)
	}
	if m, err := spied.NextMsg(300 * time.Millisecond); err == nil {
		t.Errorf("a customer's watcher heard %q", m.Data)
	}
	// no bus at all, as on a single host
	none, _ := service.NewPolicyChangePublisher("")
	none.RingWork("p1")
	if err := errors.Join(none.HearWork(nil), (*service.PolicyChangePublisher)(nil).HearWork(nil)); err != nil {
		t.Error(err)
	}
	(*service.PolicyChangePublisher)(nil).RingWork("p1")
}
