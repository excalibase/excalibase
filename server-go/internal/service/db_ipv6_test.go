package service

import (
	"context"
	"errors"
	"net/netip"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

const (
	ipv6MetalLBPool = "excalibase-db-edge-v6"
	ipv6Listed      = "2001:db8:1::/48"
	ipv4Listed      = "198.51.100.7"
)

// fakeIPv6Store hands out addresses from the range in order, quarantining released ones.
type fakeIPv6Store struct {
	mu          sync.Mutex
	held        map[string]netip.Addr
	quarantined map[netip.Addr]bool
	allocErr    error
}

func newFakeIPv6Store() *fakeIPv6Store {
	return &fakeIPv6Store{held: map[string]netip.Addr{}, quarantined: map[netip.Addr]bool{}}
}

func (f *fakeIPv6Store) AllocateDatabaseIPv6(_ context.Context, projectID string, ipv6Range domain.DBIPv6Range, _ time.Duration) (netip.Addr, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.allocErr != nil {
		return netip.Addr{}, f.allocErr
	}
	if held, ok := f.held[projectID]; ok {
		return held, nil
	}
	used := map[netip.Addr]bool{}
	for _, address := range f.held {
		used[address] = true
	}
	for address := range f.quarantined {
		used[address] = true
	}
	address, err := ipv6Range.Pick(used, func() uint64 { return 0 })
	if err != nil {
		return netip.Addr{}, err
	}
	f.held[projectID] = address
	return address, nil
}

func (f *fakeIPv6Store) GetDatabaseIPv6(_ context.Context, projectID string) (netip.Addr, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	address, ok := f.held[projectID]
	return address, ok, nil
}

func (f *fakeIPv6Store) ReleaseDatabaseIPv6(_ context.Context, projectID string, _ time.Time) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if address, ok := f.held[projectID]; ok {
		f.quarantined[address] = true
		delete(f.held, projectID)
	}
	return nil
}

var _ storage.DBIPv6AddressStore = (*fakeIPv6Store)(nil)

type ipv6Harness struct {
	*endpointHarness
	addresses *fakeIPv6Store
	dns       *fakeHostRecords
}

func testIPv6Range(t *testing.T) domain.DBIPv6Range {
	t.Helper()
	ipv6Range, err := domain.ParseDBIPv6Range("2001:db8:0:2a::/64", "2001:db8:0:2a:db00::/120", []string{"2001:db8:0:2a::1"})
	if err != nil {
		t.Fatal(err)
	}
	return ipv6Range
}

func newIPv6Harness(t *testing.T, on bool) *ipv6Harness {
	t.Helper()
	h := newEndpointHarness(t, "ACTIVE")
	h.kube.PoolAddresses = map[string]string{"": defaultEdgeAddress}
	addresses := newFakeIPv6Store()
	dns := &fakeHostRecords{records: map[string]string{}}
	h.svc.UseIPv6(DBIPv6Config{
		Store: addresses, Range: testIPv6Range(t), MetalLBPool: ipv6MetalLBPool, DNS: dns,
	})
	h.svc.ipv6.addressTimeout, h.svc.ipv6.addressPoll = 20*time.Millisecond, time.Millisecond
	return &ipv6Harness{endpointHarness: h, addresses: addresses, dns: dns}
}

func ipv6ServiceKey() string {
	return endpointNamespace + "/" + domain.DBEndpointServiceName(domain.NewInfraNames(endpointProject)) + ipv6ServiceSuffix
}

func (h *ipv6Harness) ipv6Service(t *testing.T) k8s.PublicDBServiceSpec {
	t.Helper()
	spec, ok := h.kube.PublicDBServices[ipv6ServiceKey()]
	if !ok {
		t.Fatal("no IPv6 Service")
	}
	return spec
}

func (h *ipv6Harness) heldAddress(t *testing.T) string {
	t.Helper()
	address, held, _ := h.addresses.GetDatabaseIPv6(context.Background(), endpointProject)
	if !held {
		t.Fatal("no IPv6 address is held")
	}
	return address.String()
}

func (h *ipv6Harness) open(t *testing.T) DBEndpointView {
	t.Helper()
	view, err := h.svc.SetPublic(context.Background(), endpointProject, true)
	if err != nil {
		t.Fatalf("SetPublic: %v", err)
	}
	return view
}

func TestDBIPv6_PublishGivesTheDatabaseItsOwnAddressThenItsRecords(t *testing.T) {
	h := newIPv6Harness(t, true)
	view := h.open(t)
	address := h.heldAddress(t)
	v4 := h.kube.PublicDBServices[endpointNamespace+"/"+domain.DBEndpointServiceName(domain.NewInfraNames(endpointProject))]
	got := h.ipv6Service(t)
	want := k8s.PublicDBServiceSpec{
		Name: domain.DBEndpointServiceName(domain.NewInfraNames(endpointProject)) + ipv6ServiceSuffix, Port: v4.Port,
		ReadWriteService: v4.ReadWriteService, SharedIPKey: publicServiceName(h.instance) + ipv6ServiceSuffix,
		AddressPool: ipv6MetalLBPool, ProjectID: endpointProject, IPv6Address: address, StandardPort: postgresPort,
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("IPv6 Service = %+v\nwant %+v", got, want)
	}
	if v4.IPv6Address != "" || v4.AddressPool != "" {
		t.Fatalf("the IPv4 Service is unchanged, got %+v", v4)
	}
	// The name's own AAAA ends the wildcard for it, so its A is written first.
	if h.dns.records[isolationHost] != defaultEdgeAddress || h.dns.aaaa[isolationHost] != address {
		t.Fatalf("A = %q, AAAA = %q", h.dns.records[isolationHost], h.dns.aaaa[isolationHost])
	}
	if view.IPv6Address != address {
		t.Fatalf("view IPv6 = %q, want %q", view.IPv6Address, address)
	}
}

func TestDBIPv6_RefusedWithTheReasonWhenNotConfigured(t *testing.T) {
	cases := map[string]func(*DBIPv6Config){
		"no DNS client":   func(c *DBIPv6Config) { c.DNS = nil },
		"no range":        func(c *DBIPv6Config) { c.Range = domain.DBIPv6Range{} },
		"no MetalLB pool": func(c *DBIPv6Config) { c.MetalLBPool = "" },
	}
	for name, unset := range cases {
		t.Run(name, func(t *testing.T) {
			h := newIPv6Harness(t, true)
			config := h.svc.ipv6.config
			unset(&config)
			h.svc.UseIPv6(config)
			_, err := h.svc.SetPublic(context.Background(), endpointProject, true)
			if !errors.Is(err, ErrDBIPv6Unavailable) {
				t.Fatalf("want ErrDBIPv6Unavailable, got %v", err)
			}
			if len(h.kube.PublicDBServices) != 0 || len(h.addresses.held) != 0 {
				t.Fatalf("nothing is created when refused: %v %v", h.kube.PublicDBServices, h.addresses.held)
			}
		})
	}
}

func TestDBIPv6_NoAAAAUntilTheServiceAnswersOnItsAddress(t *testing.T) {
	h := newIPv6Harness(t, true)
	h.kube.IPv6Unassigned = map[string]bool{domain.DBEndpointServiceName(domain.NewInfraNames(endpointProject)) + ipv6ServiceSuffix: true}
	if _, err := h.svc.SetPublic(context.Background(), endpointProject, true); !errors.Is(err, ErrDBIPv6NotObserved) {
		t.Fatalf("want ErrDBIPv6NotObserved, got %v", err)
	}
	if len(h.dns.aaaa) != 0 || len(h.dns.records) != 0 {
		t.Fatalf("records written before the address read back: %v %v", h.dns.records, h.dns.aaaa)
	}
	if endpoint, _ := h.store.GetDatabaseEndpoint(context.Background(), endpointProject); endpoint.PublicEnabled {
		t.Fatal("an unconfirmed publish is not recorded")
	}
}

func TestDBIPv6_ARecordThatReadsBackWrongIsAnError(t *testing.T) {
	h := newIPv6Harness(t, true)
	stale := "203.0.113.99"
	h.dns.stale = &stale
	if _, err := h.svc.SetPublic(context.Background(), endpointProject, true); !errors.Is(err, ErrDBIPv6NotObserved) {
		t.Fatalf("want ErrDBIPv6NotObserved, got %v", err)
	}
	if len(h.dns.aaaa) != 0 {
		t.Fatal("no AAAA while the name's A record is not confirmed")
	}
}

func TestDBIPv6_ClosingThePortReleasesTheAddressAndTheRecords(t *testing.T) {
	h := newIPv6Harness(t, true)
	h.open(t)
	address := netip.MustParseAddr(h.heldAddress(t))
	if _, err := h.svc.SetPublic(context.Background(), endpointProject, false); err != nil {
		t.Fatal(err)
	}
	if _, ok := h.kube.PublicDBServices[ipv6ServiceKey()]; ok {
		t.Fatal("the IPv6 Service must go")
	}
	if len(h.addresses.held) != 0 || !h.addresses.quarantined[address] {
		t.Fatalf("held %v, quarantined %v", h.addresses.held, h.addresses.quarantined)
	}
	if len(h.dns.records) != 0 || len(h.dns.aaaa) != 0 {
		t.Fatalf("records left: %v %v", h.dns.records, h.dns.aaaa)
	}
}

func TestDBIPv6_ReleaseOnTeardownFreesTheAddress(t *testing.T) {
	h := newIPv6Harness(t, true)
	h.open(t)
	if err := h.svc.Release(context.Background(), h.instance); err != nil {
		t.Fatal(err)
	}
	if len(h.addresses.held) != 0 || len(h.addresses.quarantined) != 1 || len(h.dns.aaaa) != 0 {
		t.Fatalf("held %v, quarantined %v, AAAA %v", h.addresses.held, h.addresses.quarantined, h.dns.aaaa)
	}
}

func TestDBIPv6_PauseWithdrawsTheServiceAndKeepsTheAddress(t *testing.T) {
	h := newIPv6Harness(t, true)
	h.open(t)
	address := h.heldAddress(t)
	if err := h.svc.Withdraw(context.Background(), h.instance); err != nil {
		t.Fatal(err)
	}
	if _, ok := h.kube.PublicDBServices[ipv6ServiceKey()]; ok {
		t.Fatal("a paused database answers on no address")
	}
	if h.heldAddress(t) != address {
		t.Fatal("the address is kept across a pause")
	}
	if err := h.svc.Publish(context.Background(), h.instance); err != nil {
		t.Fatal(err)
	}
	if h.ipv6Service(t).IPv6Address != address {
		t.Fatal("a resume comes back on the same address")
	}
}

func TestDBIPv6_ADocumentDBProjectSharesItsAddressAcrossBothProtocols(t *testing.T) {
	h := newIPv6Harness(t, true)
	h.instance.DocumentDB = true
	h.svc.instances = &stubInstanceLookup{inst: h.instance}
	h.open(t)
	address := h.heldAddress(t)
	mongo, ok := h.kube.PublicDBServices[endpointNamespace+"/"+domain.DBEndpointMongoServiceName(domain.NewInfraNames(endpointProject))+ipv6ServiceSuffix]
	if !ok {
		t.Fatal("no IPv6 Service for the Mongo gateway")
	}
	if mongo.IPv6Address != address || mongo.SharedIPKey != h.ipv6Service(t).SharedIPKey || mongo.StandardPort != mongoStandardPort {
		t.Fatalf("mongo IPv6 Service = %+v", mongo)
	}
}

func TestDBIPv6_AMySQLProjectAnswersOnItsStandardPort(t *testing.T) {
	h := newIPv6Harness(t, true)
	inst := endpointInstance("ACTIVE")
	inst.DBType = domain.MySQL
	specs := h.svc.ipv6Mirror(inst, "2001:db8:0:2a:db00::2", h.svc.publicSpecs(inst, 30001, 0), sourcePolicy{})
	if len(specs) != 1 || specs[0].StandardPort != mysqlPort || specs[0].Name != inst.ProjectID+"-mysql-public"+ipv6ServiceSuffix {
		t.Fatalf("specs = %+v", specs)
	}
}

func TestDBIPv6_AnAllocationFailureCreatesNoIPv6Service(t *testing.T) {
	h := newIPv6Harness(t, true)
	h.addresses.allocErr = domain.ErrDBIPv6Exhausted
	if _, err := h.svc.SetPublic(context.Background(), endpointProject, true); !errors.Is(err, domain.ErrDBIPv6Exhausted) {
		t.Fatalf("want ErrDBIPv6Exhausted, got %v", err)
	}
	if _, ok := h.kube.PublicDBServices[ipv6ServiceKey()]; ok {
		t.Fatal("no IPv6 Service without an address")
	}
}

func TestDBIPv6_AnAAAARecordThatReadsBackWrongIsAnError(t *testing.T) {
	h := newIPv6Harness(t, true)
	stale := "2001:db8:0:2a:db00::99"
	h.dns.staleIPv6 = &stale
	if _, err := h.svc.SetPublic(context.Background(), endpointProject, true); !errors.Is(err, ErrDBIPv6NotObserved) {
		t.Fatalf("want ErrDBIPv6NotObserved, got %v", err)
	}
}

// Records that cannot be removed must never point at an address handed to someone else.
func TestDBIPv6_WithoutADNSClientAClosedDatabaseKeepsItsAddress(t *testing.T) {
	h := newIPv6Harness(t, true)
	h.open(t)
	address := h.heldAddress(t)
	config := h.svc.ipv6.config
	config.DNS = nil
	h.svc.UseIPv6(config)
	if _, err := h.svc.SetPublic(context.Background(), endpointProject, false); err != nil {
		t.Fatal(err)
	}
	if _, ok := h.kube.PublicDBServices[ipv6ServiceKey()]; ok {
		t.Fatal("the IPv6 Service still goes")
	}
	if h.heldAddress(t) != address || len(h.addresses.quarantined) != 0 {
		t.Fatal("the address stays held while its records cannot be removed")
	}
}
