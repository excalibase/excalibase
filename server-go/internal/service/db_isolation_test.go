package service

import (
	"context"
	"errors"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

const (
	isolationPool       = "excalibase-db-quarantine"
	defaultEdgePool     = "excalibase-db-default"
	isolationAddress    = "203.0.113.20"
	defaultEdgeAddress  = "203.0.113.10"
	isolationHost       = endpointProject + ".db.excalibase.io"
	quarantineSharedKey = "excalibase-db-edge-quarantine"
)

// fakePoolStore keeps each project's pool in memory, defaulting like the table.
type fakePoolStore struct {
	mu     sync.Mutex
	pools  map[string]domain.DBAddressPool
	setErr error
	rows   map[string]bool
}

func newFakePoolStore(projects ...string) *fakePoolStore {
	rows := map[string]bool{}
	for _, project := range projects {
		rows[project] = true
	}
	return &fakePoolStore{pools: map[string]domain.DBAddressPool{}, rows: rows}
}

func (f *fakePoolStore) GetDatabaseAddressPool(_ context.Context, projectID string) (domain.DBAddressPool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if pool, ok := f.pools[projectID]; ok {
		return pool, nil
	}
	return domain.DBAddressPoolDefault, nil
}

func (f *fakePoolStore) SetDatabaseAddressPool(ctx context.Context, projectID string, pool domain.DBAddressPool) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	if f.setErr != nil {
		return f.setErr
	}
	if !f.rows[projectID] {
		return storage.ErrNoDatabaseEndpointRow
	}
	if pool == domain.DBAddressPoolQuarantine {
		for other, held := range f.pools {
			if other != projectID && held == domain.DBAddressPoolQuarantine {
				return storage.ErrDBAddressPoolInUse
			}
		}
	}
	f.pools[projectID] = pool
	return nil
}

func (f *fakePoolStore) ListIsolatedDatabases(context.Context) ([]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	projects := []string{}
	for project, pool := range f.pools {
		if pool == domain.DBAddressPoolQuarantine {
			projects = append(projects, project)
		}
	}
	return projects, nil
}

// fakeHostRecords is the DNS zone: one A and one AAAA address per name.
type fakeHostRecords struct {
	records  map[string]string
	aaaa     map[string]string
	pointErr error
	clearErr error
	// stale makes every read-back answer this instead of what was written.
	stale *string
	// staleIPv6 does the same for the AAAA read-back.
	staleIPv6 *string
	// misconfiguredA and misconfiguredAAAA model a record with the right
	// address but a wrong TTL or proxied on, which reads back as not current.
	misconfiguredA, misconfiguredAAAA bool
	// points counts the writes.
	points int
}

// HostRecordCurrent is whether the A record is exactly as this platform writes it.
func (f *fakeHostRecords) HostRecordCurrent(ctx context.Context, host, address string) (bool, error) {
	got, err := f.HostAddress(ctx, host)
	return err == nil && got == address && !f.misconfiguredA, err
}

// HostIPv6RecordCurrent is the same for the AAAA record.
func (f *fakeHostRecords) HostIPv6RecordCurrent(ctx context.Context, host, address string) (bool, error) {
	got, err := f.HostIPv6Address(ctx, host)
	return err == nil && got == address && !f.misconfiguredAAAA, err
}

func (f *fakeHostRecords) PointHost(_ context.Context, host, address string) error {
	if f.pointErr != nil {
		return f.pointErr
	}
	f.records[host] = address
	f.points++
	f.misconfiguredA = false
	return nil
}

func (f *fakeHostRecords) HostAddress(_ context.Context, host string) (string, error) {
	if f.stale != nil {
		return *f.stale, nil
	}
	return f.records[host], nil
}

func (f *fakeHostRecords) ClearHost(_ context.Context, host string) error {
	if f.clearErr != nil {
		return f.clearErr
	}
	delete(f.records, host)
	return nil
}

func (f *fakeHostRecords) PointHostIPv6(_ context.Context, host, address string) error {
	if f.pointErr != nil {
		return f.pointErr
	}
	if f.aaaa == nil {
		f.aaaa = map[string]string{}
	}
	f.aaaa[host] = address
	f.points++
	f.misconfiguredAAAA = false
	return nil
}

func (f *fakeHostRecords) HostIPv6Address(_ context.Context, host string) (string, error) {
	if f.staleIPv6 != nil {
		return *f.staleIPv6, nil
	}
	return f.aaaa[host], nil
}

func (f *fakeHostRecords) ClearHostIPv6(_ context.Context, host string) error {
	if f.clearErr != nil {
		return f.clearErr
	}
	delete(f.aaaa, host)
	return nil
}

type isolationHarness struct {
	*readHarness
	pools     *fakePoolStore
	dns       *fakeHostRecords
	isolation *DBIsolationService
}

func newIsolationHarness(t *testing.T) *isolationHarness {
	t.Helper()
	h := newReadHarness(t, 2, true)
	h.kube.PoolAddresses = map[string]string{"": defaultEdgeAddress, defaultEdgePool: defaultEdgeAddress, isolationPool: isolationAddress}
	h.openPublic(t)
	h.enable(t)
	pools := newFakePoolStore(endpointProject)
	h.svc.UseAddressPools(pools, isolationPool, defaultEdgePool)
	dns := &fakeHostRecords{records: map[string]string{}}
	isolation := NewDBIsolationService(DBIsolationConfig{
		Endpoints: h.svc, Republish: h.reader, Pools: pools, DNS: dns,
		Pool: isolationPool, Address: isolationAddress,
	})
	isolation.addressTimeout, isolation.addressPoll = 50*time.Millisecond, time.Millisecond
	return &isolationHarness{readHarness: h, pools: pools, dns: dns, isolation: isolation}
}

func (h *isolationHarness) rendered(t *testing.T, name string) k8s.PublicDBServiceSpec {
	t.Helper()
	spec, ok := h.kube.PublicDBServices[endpointNamespace+"/"+name]
	if !ok {
		t.Fatalf("no Service %s", name)
	}
	return spec
}

func projectServiceNames() []string {
	return []string{domain.DBEndpointServiceName(domain.NewInfraNames(endpointProject)), domain.DBReadAddressServiceName(domain.NewInfraNames(endpointProject), domain.PostgreSQL)}
}

func TestIsolate_MovesEveryServiceThenTheNameAndReadsBothBack(t *testing.T) {
	h := newIsolationHarness(t)
	result, err := h.isolation.Isolate(context.Background(), endpointProject)
	if err != nil {
		t.Fatalf("Isolate: %v", err)
	}
	for _, name := range projectServiceNames() {
		spec := h.rendered(t, name)
		if spec.AddressPool != isolationPool || spec.SharedIPKey != quarantineSharedKey {
			t.Errorf("%s pool %q key %q", name, spec.AddressPool, spec.SharedIPKey)
		}
	}
	if h.dns.records[isolationHost] != isolationAddress {
		t.Errorf("dns = %v", h.dns.records)
	}
	if pool, _ := h.pools.GetDatabaseAddressPool(context.Background(), endpointProject); pool != domain.DBAddressPoolQuarantine {
		t.Errorf("pool = %q", pool)
	}
	want := DBIsolationResult{ProjectID: endpointProject, Host: isolationHost, Pool: domain.DBAddressPoolQuarantine, ServiceAddress: isolationAddress, DNSAddress: isolationAddress}
	if result != want {
		t.Errorf("result = %+v, want %+v", result, want)
	}
}

func TestIsolate_AResumeAfterwardsKeepsTheQuarantinePool(t *testing.T) {
	h := newIsolationHarness(t)
	if _, err := h.isolation.Isolate(context.Background(), endpointProject); err != nil {
		t.Fatal(err)
	}
	if err := h.reader.Publish(context.Background(), h.instance); err != nil {
		t.Fatal(err)
	}
	if spec := h.rendered(t, projectServiceNames()[0]); spec.AddressPool != isolationPool {
		t.Fatalf("a re-render dropped the pool: %+v", spec)
	}
}

func TestRestore_MovesBackAndRemovesTheRecord(t *testing.T) {
	h := newIsolationHarness(t)
	if _, err := h.isolation.Isolate(context.Background(), endpointProject); err != nil {
		t.Fatal(err)
	}
	result, err := h.isolation.Restore(context.Background(), endpointProject)
	if err != nil {
		t.Fatalf("Restore: %v", err)
	}
	for _, name := range projectServiceNames() {
		spec := h.rendered(t, name)
		if spec.AddressPool != defaultEdgePool || spec.SharedIPKey != "excalibase-db-edge" {
			t.Errorf("%s pool %q key %q", name, spec.AddressPool, spec.SharedIPKey)
		}
	}
	if _, still := h.dns.records[isolationHost]; still {
		t.Errorf("record left: %v", h.dns.records)
	}
	want := DBIsolationResult{ProjectID: endpointProject, Host: isolationHost, Pool: domain.DBAddressPoolDefault, ServiceAddress: defaultEdgeAddress}
	if result != want {
		t.Errorf("result = %+v, want %+v", result, want)
	}
}

func TestIsolate_RefusedWithoutADNSClientAndNothingChanges(t *testing.T) {
	h := newIsolationHarness(t)
	h.isolation.dns = nil
	before := h.rendered(t, projectServiceNames()[0])
	_, err := h.isolation.Isolate(context.Background(), endpointProject)
	if !errors.Is(err, ErrDBIsolationUnavailable) {
		t.Fatalf("err = %v, want ErrDBIsolationUnavailable", err)
	}
	if _, err := h.isolation.Restore(context.Background(), endpointProject); !errors.Is(err, ErrDBIsolationUnavailable) {
		t.Fatalf("restore err = %v", err)
	}
	if after := h.rendered(t, projectServiceNames()[0]); !reflect.DeepEqual(before, after) {
		t.Fatalf("a refused isolate re-rendered the Service: %+v", after)
	}
	if pool, _ := h.pools.GetDatabaseAddressPool(context.Background(), endpointProject); pool != domain.DBAddressPoolDefault {
		t.Fatalf("pool = %q", pool)
	}
}

func TestIsolate_RefusedWithoutAPool(t *testing.T) {
	h := newIsolationHarness(t)
	h.isolation.pool = ""
	if _, err := h.isolation.Isolate(context.Background(), endpointProject); !errors.Is(err, ErrDBIsolationUnavailable) {
		t.Fatalf("err = %v", err)
	}
}

func TestStatus_SaysWhyTheActionIsUnavailable(t *testing.T) {
	h := newIsolationHarness(t)
	status, err := h.isolation.Status(context.Background())
	if err != nil || !status.Available || status.Mode != DBIsolationModeCluster || status.Reason != "" {
		t.Fatalf("configured status = %+v, %v", status, err)
	}
	h.isolation.dns = nil
	status, _ = h.isolation.Status(context.Background())
	if status.Available || status.Reason != errNoIsolationDNS.Error() {
		t.Fatalf("no DNS status = %+v", status)
	}
	h.isolation.pool = ""
	status, _ = h.isolation.Status(context.Background())
	if status.Available || status.Reason != errNoIsolationPool.Error() {
		t.Fatalf("no pool status = %+v", status)
	}
}

func TestStatus_ListsTheIsolatedDatabases(t *testing.T) {
	h := newIsolationHarness(t)
	if _, err := h.isolation.Isolate(context.Background(), endpointProject); err != nil {
		t.Fatal(err)
	}
	status, err := h.isolation.Status(context.Background())
	if err != nil || !reflect.DeepEqual(status.Isolated, []string{endpointProject}) {
		t.Fatalf("status = %+v, %v", status, err)
	}
}

func TestIsolate_AServiceThatNeverTakesTheAddressIsPutBack(t *testing.T) {
	h := newIsolationHarness(t)
	h.kube.PoolAddresses[isolationPool] = ""
	_, err := h.isolation.Isolate(context.Background(), endpointProject)
	if !errors.Is(err, ErrDBIsolationNotObserved) {
		t.Fatalf("err = %v, want ErrDBIsolationNotObserved", err)
	}
	h.assertBackOnDefault(t)
}

func TestIsolate_ADNSFailureIsPutBack(t *testing.T) {
	h := newIsolationHarness(t)
	h.dns.pointErr = errors.New("cloudflare answered 403")
	if _, err := h.isolation.Isolate(context.Background(), endpointProject); err == nil {
		t.Fatal("a failed DNS write reported success")
	}
	h.assertBackOnDefault(t)
}

func TestIsolate_ARecordThatReadsBackWrongIsPutBack(t *testing.T) {
	h := newIsolationHarness(t)
	wrong := defaultEdgeAddress
	h.dns.stale = &wrong
	if _, err := h.isolation.Isolate(context.Background(), endpointProject); !errors.Is(err, ErrDBIsolationNotObserved) {
		t.Fatalf("err = %v, want ErrDBIsolationNotObserved", err)
	}
	h.dns.stale = nil
	h.assertBackOnDefault(t)
}

func TestRestore_ARecordThatWillNotGoIsAnError(t *testing.T) {
	h := newIsolationHarness(t)
	if _, err := h.isolation.Isolate(context.Background(), endpointProject); err != nil {
		t.Fatal(err)
	}
	h.dns.clearErr = errors.New("cloudflare answered 500")
	if _, err := h.isolation.Restore(context.Background(), endpointProject); err == nil {
		t.Fatal("a record left in place reported success")
	}
	if pool, _ := h.pools.GetDatabaseAddressPool(context.Background(), endpointProject); pool != domain.DBAddressPoolQuarantine {
		t.Fatalf("a failed restore must leave the database isolated, pool = %q", pool)
	}
}

func TestIsolate_ADatabaseWithNoPublicPortIsRefused(t *testing.T) {
	h := newIsolationHarness(t)
	if _, err := h.reader.SetPublic(context.Background(), endpointProject, false); err != nil {
		t.Fatal(err)
	}
	if _, err := h.isolation.Isolate(context.Background(), endpointProject); !errors.Is(err, ErrDBIsolationNotPublic) {
		t.Fatalf("err = %v, want ErrDBIsolationNotPublic", err)
	}
}

func TestIsolate_APausedDatabaseIsRefused(t *testing.T) {
	h := newIsolationHarness(t)
	h.instance.Status = "PAUSED"
	if _, err := h.isolation.Isolate(context.Background(), endpointProject); !errors.Is(err, ErrDBIsolationNotServable) {
		t.Fatalf("err = %v, want ErrDBIsolationNotServable", err)
	}
}

func TestIsolate_AnUnknownProjectIsNotFound(t *testing.T) {
	h := newIsolationHarness(t)
	if _, err := h.isolation.Isolate(context.Background(), "proj-nobody"); !errors.Is(err, ErrDBIsolationProjectNotFound) {
		t.Fatalf("err = %v", err)
	}
}

func TestIsolate_TakesTheProjectLease(t *testing.T) {
	h := newIsolationHarness(t)
	release, claimed, err := h.svc.claimer.Claim(context.Background(), endpointProject, OperationPause)
	if err != nil || !claimed {
		t.Fatal("could not hold the lease")
	}
	defer release()
	if _, err := h.isolation.Isolate(context.Background(), endpointProject); !errors.Is(err, ErrProjectOperationRunning) {
		t.Fatalf("err = %v, want ErrProjectOperationRunning", err)
	}
}

func TestPlacement_AQuarantinedProjectWithNoPoolConfiguredIsRefusedNotRenderedOnTheDefault(t *testing.T) {
	h := newIsolationHarness(t)
	if _, err := h.isolation.Isolate(context.Background(), endpointProject); err != nil {
		t.Fatal(err)
	}
	h.svc.UseAddressPools(h.pools, "", defaultEdgePool)
	if err := h.reader.Publish(context.Background(), h.instance); err == nil {
		t.Fatal("rendered a quarantined database with no pool to put it in")
	}
}

func TestPlacement_TheDefaultPoolRendersEveryServiceAsBefore(t *testing.T) {
	plain := newReadHarness(t, 2, true)
	plain.openPublic(t)
	plain.enable(t)
	pooled := newReadHarness(t, 2, true)
	pooled.svc.UseAddressPools(newFakePoolStore(endpointProject), isolationPool, defaultEdgePool)
	pooled.openPublic(t)
	pooled.enable(t)
	for _, name := range projectServiceNames() {
		key := endpointNamespace + "/" + name
		got := pooled.kube.PublicDBServices[key]
		if got.AddressPool != defaultEdgePool {
			t.Errorf("%s is on pool %q, want the named default pool", name, got.AddressPool)
		}
		got.AddressPool = ""
		if !reflect.DeepEqual(plain.kube.PublicDBServices[key], got) {
			t.Errorf("%s differs: %+v vs %+v", name, plain.kube.PublicDBServices[key], pooled.kube.PublicDBServices[key])
		}
	}
}

func TestPlacement_UnconfiguredIsolationRendersEveryServiceExactlyAsBefore(t *testing.T) {
	plain := newReadHarness(t, 2, true)
	plain.openPublic(t)
	plain.enable(t)
	unconfigured := newReadHarness(t, 2, true)
	unconfigured.svc.UseAddressPools(newFakePoolStore(endpointProject), "", "")
	unconfigured.openPublic(t)
	unconfigured.enable(t)
	for _, name := range projectServiceNames() {
		key := endpointNamespace + "/" + name
		if !reflect.DeepEqual(plain.kube.PublicDBServices[key], unconfigured.kube.PublicDBServices[key]) {
			t.Errorf("%s differs: %+v vs %+v", name, plain.kube.PublicDBServices[key], unconfigured.kube.PublicDBServices[key])
		}
	}
}

func TestRelease_WithNoDNSClientLeavesAnIsolatedDatabaseToTheZoneAndDoesNotPanic(t *testing.T) {
	h := newIsolationHarness(t)
	if _, err := h.isolation.Isolate(context.Background(), endpointProject); err != nil {
		t.Fatal(err)
	}
	if err := h.svc.Release(context.Background(), h.instance); err != nil {
		t.Fatalf("Release with pools wired and no DNS client = %v", err)
	}
}

func (h *isolationHarness) assertBackOnDefault(t *testing.T) {
	t.Helper()
	if pool, _ := h.pools.GetDatabaseAddressPool(context.Background(), endpointProject); pool != domain.DBAddressPoolDefault {
		t.Errorf("pool = %q, want the default back", pool)
	}
	for _, name := range projectServiceNames() {
		if spec := h.rendered(t, name); spec.AddressPool != defaultEdgePool {
			t.Errorf("%s left on %q", name, spec.AddressPool)
		}
	}
	if _, still := h.dns.records[isolationHost]; still {
		t.Errorf("record left: %v", h.dns.records)
	}
}

func TestSingleHostIsolation_AnswersHostOnly(t *testing.T) {
	isolation := NewSingleHostIsolation()
	status, err := isolation.Status(context.Background())
	if err != nil || status.Mode != DBIsolationModeHostOnly || status.Available || status.Reason == "" {
		t.Fatalf("status = %+v, %v", status, err)
	}
	if _, err := isolation.Isolate(context.Background(), endpointProject); !errors.Is(err, ErrDBIsolationUnavailable) {
		t.Fatalf("isolate = %v", err)
	}
	if _, err := isolation.Restore(context.Background(), endpointProject); !errors.Is(err, ErrDBIsolationUnavailable) {
		t.Fatalf("restore = %v", err)
	}
}

func TestUnconfiguredIsolation_SaysThereAreNoPublicEndpoints(t *testing.T) {
	isolation := NewDBIsolationService(DBIsolationConfig{})
	status, err := isolation.Status(context.Background())
	if err != nil || status.Available || status.Reason != ErrDBEndpointNotConfigured.Error() {
		t.Fatalf("status = %+v, %v", status, err)
	}
	if _, err := isolation.Isolate(context.Background(), endpointProject); !errors.Is(err, ErrDBIsolationUnavailable) {
		t.Fatalf("isolate = %v", err)
	}
}

func TestIsolate_AServiceLeftOnTheSharedAddressIsNotIsolated(t *testing.T) {
	h := newIsolationHarness(t)
	h.kube.PoolAddresses[isolationPool] = defaultEdgeAddress
	if _, err := h.isolation.Isolate(context.Background(), endpointProject); !errors.Is(err, ErrDBIsolationNotObserved) {
		t.Fatalf("err = %v, want ErrDBIsolationNotObserved", err)
	}
	if _, still := h.dns.records[isolationHost]; still {
		t.Fatal("the name moved although the Service did not")
	}
}

func TestRestore_AServiceStillOnTheQuarantineAddressIsNotRestored(t *testing.T) {
	h := newIsolationHarness(t)
	if _, err := h.isolation.Isolate(context.Background(), endpointProject); err != nil {
		t.Fatal(err)
	}
	h.kube.PoolAddresses[defaultEdgePool] = isolationAddress
	if _, err := h.isolation.Restore(context.Background(), endpointProject); !errors.Is(err, ErrDBIsolationNotObserved) {
		t.Fatalf("err = %v, want ErrDBIsolationNotObserved", err)
	}
	if h.dns.records[isolationHost] != isolationAddress {
		t.Fatalf("the record must stay while the Service has not moved back: %v", h.dns.records)
	}
}

func TestRestore_AServiceWithNoAddressYetIsNotRestored(t *testing.T) {
	h := newIsolationHarness(t)
	if _, err := h.isolation.Isolate(context.Background(), endpointProject); err != nil {
		t.Fatal(err)
	}
	h.kube.PoolAddresses[defaultEdgePool] = ""
	if _, err := h.isolation.Restore(context.Background(), endpointProject); !errors.Is(err, ErrDBIsolationNotObserved) {
		t.Fatalf("err = %v, want ErrDBIsolationNotObserved", err)
	}
}

func TestRestore_FailsWhenTheDefaultPoolIsNotNamedBecauseMetalLBKeepsTheQuarantineAddress(t *testing.T) {
	h := newIsolationHarness(t)
	if _, err := h.isolation.Isolate(context.Background(), endpointProject); err != nil {
		t.Fatal(err)
	}
	h.svc.UseAddressPools(h.pools, isolationPool, "")
	if _, err := h.isolation.Restore(context.Background(), endpointProject); !errors.Is(err, ErrDBIsolationNotObserved) {
		t.Fatalf("err = %v: a Service with no pool named stays where it is", err)
	}
}

func TestIsolate_RefusedWhileAnotherDatabaseIsOnTheQuarantineAddress(t *testing.T) {
	h := newIsolationHarness(t)
	h.pools.pools["proj-other"] = domain.DBAddressPoolQuarantine
	_, err := h.isolation.Isolate(context.Background(), endpointProject)
	if !errors.Is(err, ErrDBIsolationAddressInUse) {
		t.Fatalf("err = %v, want ErrDBIsolationAddressInUse", err)
	}
	if pool, _ := h.pools.GetDatabaseAddressPool(context.Background(), endpointProject); pool != domain.DBAddressPoolDefault {
		t.Errorf("pool = %q, want the default untouched", pool)
	}
	if _, moved := h.dns.records[isolationHost]; moved {
		t.Error("the name moved although the address is taken")
	}
}

func TestIsolate_AnAlreadyIsolatedDatabaseCanBeIsolatedAgain(t *testing.T) {
	h := newIsolationHarness(t)
	for range 2 {
		if _, err := h.isolation.Isolate(context.Background(), endpointProject); err != nil {
			t.Fatal(err)
		}
	}
}

func TestIsolate_ACancelledRequestStillPutsTheMoveBack(t *testing.T) {
	h := newIsolationHarness(t)
	h.kube.PoolAddresses[isolationPool] = ""
	h.isolation.addressTimeout = 200 * time.Millisecond
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(20*time.Millisecond, cancel)
	if _, err := h.isolation.Isolate(ctx, endpointProject); err == nil {
		t.Fatal("an unconfirmed move reported success")
	}
	h.assertBackOnDefault(t)
}

func TestIsolate_APutBackThatFailsIsReportedAsSuch(t *testing.T) {
	h := newIsolationHarness(t)
	h.dns.pointErr = errors.New("cloudflare answered 403")
	h.dns.clearErr = errors.New("cloudflare answered 500")
	_, err := h.isolation.Isolate(context.Background(), endpointProject)
	if !errors.Is(err, ErrDBIsolationPutBackFailed) {
		t.Fatalf("err = %v, want ErrDBIsolationPutBackFailed", err)
	}
}

func TestStatus_ListsIsolatedDatabasesEvenWhenTheActionIsUnavailable(t *testing.T) {
	h := newIsolationHarness(t)
	if _, err := h.isolation.Isolate(context.Background(), endpointProject); err != nil {
		t.Fatal(err)
	}
	h.isolation.dns = nil
	status, err := h.isolation.Status(context.Background())
	if err != nil || status.Available || !reflect.DeepEqual(status.Isolated, []string{endpointProject}) {
		t.Fatalf("status = %+v, %v", status, err)
	}
}

func TestRelease_ClearsTheNameOfAnIsolatedDatabase(t *testing.T) {
	h := newIsolationHarness(t)
	if _, err := h.isolation.Isolate(context.Background(), endpointProject); err != nil {
		t.Fatal(err)
	}
	h.svc.UseIsolationDNS(h.dns)
	if err := h.svc.Release(context.Background(), h.instance); err != nil {
		t.Fatal(err)
	}
	if _, left := h.dns.records[isolationHost]; left {
		t.Fatalf("the record outlived the project: %v", h.dns.records)
	}
}

func TestRelease_FailsWhenTheNameCannotBeCleared(t *testing.T) {
	h := newIsolationHarness(t)
	if _, err := h.isolation.Isolate(context.Background(), endpointProject); err != nil {
		t.Fatal(err)
	}
	h.svc.UseIsolationDNS(h.dns)
	h.dns.clearErr = errors.New("cloudflare answered 500")
	if err := h.svc.Release(context.Background(), h.instance); err == nil {
		t.Fatal("teardown went on past a record it could not remove")
	}
}

func TestRelease_LeavesTheZoneAloneForADatabaseThatWasNeverIsolated(t *testing.T) {
	h := newIsolationHarness(t)
	h.svc.UseIsolationDNS(h.dns)
	h.dns.clearErr = errors.New("must not be called")
	if err := h.svc.Release(context.Background(), h.instance); err != nil {
		t.Fatal(err)
	}
}
