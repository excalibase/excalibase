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

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/natsauth"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/excalibase/provisioning-poc/internal/storage/postgres"
	"github.com/excalibase/provisioning-poc/internal/testutil/pgstore"
	"github.com/excalibase/provisioning-poc/internal/testutil/testimages"
)

// The real start, with no switch set and no kind on the queue: two servers, one note. The note is lost, staff are told once,
// nothing may be removed, staff look and let it go on.
func TestTheQueueRunsOnEveryServer(t *testing.T) {
	ctx := t.Context()
	store := pgstore.New(t)
	alerts := service.NewAlertingService(t.TempDir())
	alerts.SetStore(store)
	clientset := fake.NewSimpleClientset()
	kube := k8s.NewClientFromInterfaces(clientset, dynamicfake.NewSimpleDynamicClient(runtime.NewScheme()))
	cfg := config.AppConfig{PodNamespace: "ours", DueWorkEnabled: false}
	gate := queueGate(cfg, store, kube)
	server := func() (*handlerDeps, func()) {
		deps := &handlerDeps{alerts: alerts}
		return deps, startQueue(cfg, store, queueParts{claimer: openJobClaimer(service.NewAdvisoryOperationClaimer(store.LifecycleLock), store, gate), kube: kube,
			provSvc: newProvisioningService(store, provisioner.NewFactory(), kube), deps: deps})
	}
	until := func(what string, ok func() bool) {
		t.Helper()
		for range 200 {
			if ok() {
				return
			}
			time.Sleep(50 * time.Millisecond)
		}
		t.Fatalf("not seen in 10 s: %s", what)
	}
	deps, stop := server()
	if deps.adminQueueHandler == nil {
		t.Fatal("no page")
	}
	notes := clientset.CoreV1().ConfigMaps("ours")
	until("the note", func() bool { _, err := notes.Get(ctx, k8s.QueueNoteName, metav1.GetOptions{}); return err == nil })
	if err := gate.Click(ctx, store.DB(), func(tx *sql.Tx) error {
		_, err := postgres.StartRouteTx(ctx, tx, storage.RouteJob{ProjectID: "p1", OrgID: "o", Route: "a kind of a newer server", Steps: []string{"one"}})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	stop()
	if err := notes.Delete(ctx, k8s.QueueNoteName, metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	_, stop1 := server()
	defer stop1()
	_, stop2 := server()
	defer stop2()
	open := func() string {
		metrics, err := alerts.OpenPlatformMetrics(ctx)
		return fmt.Sprint(metrics, err)
	}
	until("staff are told", func() bool { return open() == "map[queue.older:true] <nil>" })
	lease := service.NewAdvisoryOperationClaimer(store.LifecycleLock)
	staff := queueStaff{Store: store, gate: gate, lease: lease}
	// Staff hold a job while a delete of today's way is at the project: they read that something still runs.
	release, _, err := lease.Claim(ctx, "p1", service.OperationDeletion)
	if err != nil {
		t.Fatal(err)
	}
	for _, busy := range []bool{true, false} {
		if found, running, err := staff.HoldRoute(ctx, "p1"); !found || running != busy || err != nil {
			t.Errorf("held: %v, still running %v, want %v, %v", found, running, busy, err)
		}
		if busy {
			release()
		}
	}
	if _, err := staff.StartRoute(ctx, "p1"); err != nil {
		t.Fatal(err)
	}
	var seen storage.Queue
	until("the stop", func() bool { seen, _ = staff.RouteQueue(ctx); return seen.StoppedAt != nil })
	claimer := openJobClaimer(service.NewAdvisoryOperationClaimer(store.LifecycleLock), store, gate)
	if _, _, err := claimer.Claim(ctx, "p1", service.OperationDeletion); !errors.Is(err, service.ErrPlatformDatabaseOlder) {
		t.Errorf("a delete meanwhile: %v", err)
	}
	if ok, err := staff.Accept(ctx, seen.Before); !ok || err != nil || seen.Before.Jobs != 1 {
		t.Fatalf("accept of %+v: %v, %v", seen.Before, ok, err)
	}
	if older, err := gate.Older(ctx); older || err != nil {
		t.Errorf("after the yes: older %v, %v", older, err)
	}
	if q, err := staff.RouteQueue(ctx); err != nil || q.Open != 1 || q.Jobs[0].Deaths != 0 {
		t.Errorf("the job of a newer server was touched: %+v, %v", q.Jobs, err)
	}
}

// The real bus with the rights we hand out: one server rings, another one hears it; a customer's watcher can do neither.
func TestTheServerMayPublishAndHearWorkChanged(t *testing.T) {
	ctx := context.Background()
	quoted := func(subjects []string) string { return `["` + strings.Join(subjects, `", "`) + `"]` }
	users := ""
	for _, who := range []string{natsauth.PrincipalProvisioning, natsauth.TenantWatcherPrincipal("alpha")} {
		perms, err := natsauth.PermissionsFor(who, "CDC")
		if err != nil {
			t.Fatal(err)
		}
		users += fmt.Sprintf("{user: %q, password: pw, permissions: {publish: {allow: %s}, subscribe: {allow: %s}}}\n", who, quoted(perms.Publish), quoted(perms.Subscribe))
	}
	bus, err := testcontainers.GenericContainer(ctx, testcontainers.GenericContainerRequest{Started: true, ContainerRequest: testcontainers.ContainerRequest{
		Image: testimages.NATS210Alpine, ExposedPorts: []string{"4222/tcp"}, Cmd: []string{"-c", "/etc/nats.conf"},
		Files:      []testcontainers.ContainerFile{{Reader: strings.NewReader("port: 4222\nauthorization { users = [\n" + users + "] }\n"), ContainerFilePath: "/etc/nats.conf", FileMode: 0o644}},
		WaitingFor: wait.ForLog("Server is ready").WithStartupTimeout(60 * time.Second),
	}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = bus.Terminate(ctx) })
	url, err := bus.PortEndpoint(ctx, "4222/tcp", "nats")
	if err != nil {
		t.Fatal(err)
	}
	server := func() *service.PolicyChangePublisher {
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
	heard := make(chan string, 8)
	a, b := server(), server()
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
	for end := time.Now().Add(5 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		a.RingWork("p1")
		if len(heard) > 0 || time.Now().After(end) {
			break
		}
	}
	select {
	case project := <-heard:
		if project != "p1" {
			t.Errorf("heard %q", project)
		}
	default:
		t.Error("the other server heard nothing")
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
