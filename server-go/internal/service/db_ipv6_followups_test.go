package service

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/k8s"
)

const (
	ipv6BannedClient = "2001:db8:dead::5"
	ipv4BannedClient = "203.0.113.7"
)

func newBannedIPv6Harness(t *testing.T) *ipv6Harness {
	t.Helper()
	h := newIPv6Harness(t, true)
	guardOn(h.svc, true, "cilium")
	h.open(t)
	return h
}

func (h *ipv6Harness) ban(t *testing.T, cidr string) {
	t.Helper()
	if _, err := h.svc.AddBan(context.Background(), endpointProject, testBan(t, endpointProject, cidr, 2)); err != nil {
		t.Fatalf("AddBan %s: %v", cidr, err)
	}
}

func TestDBIPv6_AnIPv4BanLeavesIPv6Open(t *testing.T) {
	h := newBannedIPv6Harness(t)
	h.ban(t, ipv4BannedClient)
	if got := h.ipv6Service(t); got.SourceRanges != nil || got.DenySourceRanges {
		t.Fatalf("IPv6 Service %+v: an IPv4 ban must not close or allow-list IPv6", got)
	}
	if v4, _ := h.publicSpec(t); !v4.deny || !slices.Equal(v4.ranges, []string{ipv4BannedClient + "/32"}) {
		t.Fatalf("IPv4 Service %+v", v4)
	}
}

func TestDBIPv6_AnIPv6BanIsADenyListOnTheIPv6ServiceOnly(t *testing.T) {
	h := newBannedIPv6Harness(t)
	h.ban(t, ipv6BannedClient)
	got := h.ipv6Service(t)
	if !got.DenySourceRanges || !slices.Equal(got.SourceRanges, []string{ipv6BannedClient + "/128"}) {
		t.Fatalf("IPv6 Service %+v: the banned address must be refused, everyone else admitted", got)
	}
}

func TestDBIPv6_AMixedBanSplitsByFamily(t *testing.T) {
	h := newBannedIPv6Harness(t)
	h.ban(t, ipv4BannedClient)
	h.ban(t, ipv6BannedClient)
	got := h.ipv6Service(t)
	if !got.DenySourceRanges || !slices.Equal(got.SourceRanges, []string{ipv6BannedClient + "/128"}) {
		t.Fatalf("IPv6 Service %+v", got)
	}
	if v4, _ := h.publicSpec(t); !v4.deny || !slices.Contains(v4.ranges, ipv4BannedClient+"/32") {
		t.Fatalf("IPv4 Service %+v", v4)
	}
}

func TestDBIPv6_TheServicesOfOneProjectShareOneSharedIPKeyFromTheirStoredName(t *testing.T) {
	h := newIPv6Harness(t, true)
	h.instance.DocumentDB = true
	h.svc.instances = &stubInstanceLookup{inst: h.instance}
	h.open(t)
	want := publicServiceName(h.instance) + ipv6ServiceSuffix
	mongo := h.kube.PublicDBServices[endpointNamespace+"/"+domain.DBEndpointMongoServiceName(domain.NewInfraNames(endpointProject))+ipv6ServiceSuffix]
	if h.ipv6Service(t).SharedIPKey != want || mongo.SharedIPKey != want {
		t.Fatalf("keys %q and %q, want both %q", h.ipv6Service(t).SharedIPKey, mongo.SharedIPKey, want)
	}
}

// IPv6 wired beside the read address: the AAAA makes clients try IPv6 first, so
// the read port must answer there too.
type ipv6ReadHarness struct {
	*readHarness
	addresses *fakeIPv6Store
	dns       *fakeHostRecords
}

func newIPv6ReadHarness(t *testing.T) *ipv6ReadHarness {
	t.Helper()
	h := newReadHarness(t, 3, true)
	h.kube.PoolAddresses = map[string]string{"": defaultEdgeAddress}
	guardOn(h.svc, true, "cilium")
	addresses := newFakeIPv6Store()
	dns := &fakeHostRecords{records: map[string]string{}}
	h.svc.UseIPv6(DBIPv6Config{
		Store: addresses, Range: testIPv6Range(t), MetalLBPool: ipv6MetalLBPool, DNS: dns,
		Flags: &switchableFlags{on: map[features.Feature]bool{features.DBIPv6: true}},
	})
	h.svc.ipv6.addressTimeout, h.svc.ipv6.addressPoll = 20e6, 1e6
	return &ipv6ReadHarness{readHarness: h, addresses: addresses, dns: dns}
}

func (h *ipv6ReadHarness) readerV6(t *testing.T) (k8s.PublicDBServiceSpec, bool) {
	t.Helper()
	spec, ok := h.kube.PublicDBServices[readerServiceKey()+ipv6ServiceSuffix]
	return spec, ok
}

func TestDBIPv6_TheReadPortIsMirroredToIPv6AndFollowsTheBans(t *testing.T) {
	h := newIPv6ReadHarness(t)
	h.openPublic(t)
	h.enable(t)
	v6, ok := h.readerV6(t)
	if !ok {
		t.Fatal("the read port has no IPv6 Service")
	}
	address, _, _ := h.addresses.GetDatabaseIPv6(context.Background(), endpointProject)
	if v6.IPv6Address != address.String() || v6.Port != h.readerSpec().Port || v6.StandardPort != 0 || v6.AddressPool != ipv6MetalLBPool {
		t.Fatalf("read port IPv6 Service %+v", v6)
	}
	primary := h.kube.PublicDBServices[endpointNamespace+"/"+publicServiceName(h.instance)+ipv6ServiceSuffix]
	if v6.SharedIPKey != primary.SharedIPKey {
		t.Fatalf("keys %q and %q must match so both share the address", v6.SharedIPKey, primary.SharedIPKey)
	}
	h.ban(t, ipv6BannedClient)
	if v6, _ = h.readerV6(t); !v6.DenySourceRanges || !slices.Equal(v6.SourceRanges, []string{ipv6BannedClient + "/128"}) {
		t.Fatalf("the ban did not reach the IPv6 read port: %+v", v6)
	}
}

func TestDBIPv6_ClosingOrPausingTheReadPortWithdrawsItsIPv6Service(t *testing.T) {
	h := newIPv6ReadHarness(t)
	h.openPublic(t)
	h.enable(t)
	ctx := context.Background()
	if err := h.reader.Withdraw(ctx, h.instance); err != nil {
		t.Fatal(err)
	}
	if _, ok := h.readerV6(t); ok {
		t.Fatal("a paused database keeps no IPv6 read Service")
	}
	if err := h.reader.Publish(ctx, h.instance); err != nil {
		t.Fatal(err)
	}
	if _, ok := h.readerV6(t); !ok {
		t.Fatal("a resume brings the IPv6 read Service back")
	}
	if _, err := h.reader.SetReadAddress(ctx, endpointProject, false); err != nil {
		t.Fatal(err)
	}
	if _, ok := h.readerV6(t); ok {
		t.Fatal("closing the read port leaves its IPv6 Service behind")
	}
}

// With the flag on but IPv6 unable to allocate, only the customer's enable is
// refused; every other publish still renders IPv4.
func TestDBIPv6_AnIPv6FailureRefusesTheEnableButNotTheOtherPublishes(t *testing.T) {
	h := newIPv6Harness(t, false)
	h.withAllowList(true)
	h.flags.set(features.DBAllowList, true)
	if _, err := h.svc.SetAllowedSources(context.Background(), endpointProject, mustAllowList(t, true)); err != nil {
		t.Fatal(err)
	}
	h.open(t)
	h.flags.set(features.DBIPv6, true)
	h.addresses.allocErr = domain.ErrDBIPv6Exhausted
	ctx := context.Background()
	if err := h.svc.Publish(ctx, h.instance); err != nil {
		t.Fatalf("a resume must render IPv4 whatever IPv6 does: %v", err)
	}
	if _, err := h.svc.SetAllowedSources(ctx, endpointProject, mustAllowList(t, false, ipv4Listed)); err != nil {
		t.Fatalf("an allow-list change must render IPv4 whatever IPv6 does: %v", err)
	}
	if got, _ := h.publicSpecRanges(t); !slices.Equal(got, []string{ipv4Listed + "/32"}) {
		t.Fatalf("IPv4 ranges %v", got)
	}
	if _, err := h.svc.SetPublic(ctx, endpointProject, true); !errors.Is(err, domain.ErrDBIPv6Exhausted) {
		t.Fatalf("the customer's enable is refused, got %v", err)
	}
}

func TestDBIPv6_WithoutDNSOnlyTheEnableIsRefused(t *testing.T) {
	h := newIPv6Harness(t, false)
	h.open(t)
	h.flags.set(features.DBIPv6, true)
	config := h.svc.ipv6.config
	config.DNS = nil
	h.svc.UseIPv6(config)
	if err := h.svc.Publish(context.Background(), h.instance); err != nil {
		t.Fatalf("a resume must render IPv4: %v", err)
	}
	if _, err := h.svc.SetPublic(context.Background(), endpointProject, true); !errors.Is(err, ErrDBIPv6Unavailable) {
		t.Fatalf("want ErrDBIPv6Unavailable, got %v", err)
	}
}

// The name's own A record must be the shared address, never one a Service
// answered on before it moved off the quarantine address.
func TestDBIPv6_TheARecordWaitsForAnAddressOffTheQuarantineAddress(t *testing.T) {
	h := newIPv6Harness(t, true)
	h.svc.UseQuarantineAddress(isolationAddress)
	h.kube.PoolAddresses[""] = isolationAddress
	if _, err := h.svc.SetPublic(context.Background(), endpointProject, true); !errors.Is(err, ErrDBIPv6NotObserved) {
		t.Fatalf("want ErrDBIPv6NotObserved, got %v", err)
	}
	if got := h.dns.records[isolationHost]; got != "" {
		t.Fatalf("an A record %q was written from the quarantine address", got)
	}
}

// While a database is isolated its IPv6 Service and AAAA are withdrawn (the
// address stays held); a restore puts them back.
func TestDBIPv6_IsolationWithdrawsIPv6AndRestoreBringsItBack(t *testing.T) {
	h := newIsolationHarness(t)
	store := newFakeIPv6Store()
	flags := &switchableFlags{on: map[features.Feature]bool{features.DBIPv6: true}}
	h.svc.UseIPv6(DBIPv6Config{Store: store, Range: testIPv6Range(t), MetalLBPool: ipv6MetalLBPool, DNS: h.dns, Flags: flags})
	h.svc.ipv6.addressTimeout, h.svc.ipv6.addressPoll = 20e6, 1e6
	ctx := context.Background()
	if err := h.svc.Publish(ctx, h.instance); err != nil {
		t.Fatal(err)
	}
	address, _, _ := store.GetDatabaseIPv6(ctx, endpointProject)
	v6Key := endpointNamespace + "/" + publicServiceName(h.instance) + ipv6ServiceSuffix
	if h.dns.aaaa[isolationHost] != address.String() {
		t.Fatalf("before: AAAA %q", h.dns.aaaa[isolationHost])
	}
	if _, err := h.isolation.Isolate(ctx, endpointProject); err != nil {
		t.Fatal(err)
	}
	if _, ok := h.kube.PublicDBServices[v6Key]; ok {
		t.Fatal("an isolated database keeps its IPv6 Service")
	}
	if got := h.dns.aaaa[isolationHost]; got != "" {
		t.Fatalf("an isolated database keeps its AAAA %q", got)
	}
	if held, _, _ := store.GetDatabaseIPv6(ctx, endpointProject); held != address {
		t.Fatal("the IPv6 address stays held while isolated")
	}
	if _, err := h.isolation.Restore(ctx, endpointProject); err != nil {
		t.Fatal(err)
	}
	if spec, ok := h.kube.PublicDBServices[v6Key]; !ok || spec.IPv6Address != address.String() {
		t.Fatalf("restore must bring the IPv6 Service back on %s, got %+v", address, spec)
	}
	if h.dns.aaaa[isolationHost] != address.String() || h.dns.records[isolationHost] != defaultEdgeAddress {
		t.Fatalf("restored: A %q AAAA %q", h.dns.records[isolationHost], h.dns.aaaa[isolationHost])
	}
}

func newIsolatedIPv6Harness(t *testing.T) (*isolationHarness, *fakeIPv6Store) {
	t.Helper()
	h := newIsolationHarness(t)
	store := newFakeIPv6Store()
	flags := &switchableFlags{on: map[features.Feature]bool{features.DBIPv6: true}}
	h.svc.UseIPv6(DBIPv6Config{Store: store, Range: testIPv6Range(t), MetalLBPool: ipv6MetalLBPool, DNS: h.dns, Flags: flags})
	h.svc.ipv6.addressTimeout, h.svc.ipv6.addressPoll = 20e6, 1e6
	if err := h.svc.Publish(context.Background(), h.instance); err != nil {
		t.Fatal(err)
	}
	return h, store
}

func v6Key(h *isolationHarness) string {
	return endpointNamespace + "/" + publicServiceName(h.instance) + ipv6ServiceSuffix
}

// The isolation withdraw fails closed: an Isolate that could not take IPv6
// down must not report success with the AAAA still pointing at the database.
func TestDBIPv6_IsolateFailsWhenTheAAAACannotBeCleared(t *testing.T) {
	h, _ := newIsolatedIPv6Harness(t)
	h.dns.clearErr = errors.New("cloudflare answered 500")
	if _, err := h.isolation.Isolate(context.Background(), endpointProject); err == nil {
		t.Fatal("Isolate reported success with the AAAA record still up")
	}
}

func TestDBIPv6_IsolateFailsWhenTheIPv6ServiceCannotBeWithdrawn(t *testing.T) {
	h, _ := newIsolatedIPv6Harness(t)
	h.kube.DeletePublicDBError = errors.New("api server refused")
	if _, err := h.isolation.Isolate(context.Background(), endpointProject); err == nil {
		t.Fatal("Isolate reported success with the IPv6 Service still up")
	}
}

func TestDBIPv6_IsolatedWithNoDNSStillWithdrawsTheIPv6Services(t *testing.T) {
	h, _ := newIsolatedIPv6Harness(t)
	if _, ok := h.kube.PublicDBServices[v6Key(h)]; !ok {
		t.Fatal("setup: the database has an IPv6 Service")
	}
	if err := h.pools.SetDatabaseAddressPool(context.Background(), endpointProject, domain.DBAddressPoolQuarantine); err != nil {
		t.Fatal(err)
	}
	config := h.svc.ipv6.config
	config.DNS = nil
	h.svc.UseIPv6(config)
	if err := h.svc.Publish(context.Background(), h.instance); err != nil {
		t.Fatal(err)
	}
	if _, ok := h.kube.PublicDBServices[v6Key(h)]; ok {
		t.Fatal("an isolated database keeps its IPv6 Service when DNS is missing")
	}
}

func TestDBIPv6_APublishWhileIsolatedNeverBringsTheReadPortBackOnIPv6(t *testing.T) {
	h, _ := newIsolatedIPv6Harness(t)
	ctx := context.Background()
	if err := h.reader.Publish(ctx, h.instance); err != nil {
		t.Fatal(err)
	}
	readerV6 := readerServiceKey() + ipv6ServiceSuffix
	if _, ok := h.kube.PublicDBServices[readerV6]; !ok {
		t.Fatal("setup: the read port has an IPv6 Service before isolation")
	}
	if _, err := h.isolation.Isolate(ctx, endpointProject); err != nil {
		t.Fatal(err)
	}
	if err := h.reader.Publish(ctx, h.instance); err != nil {
		t.Fatal(err)
	}
	if _, ok := h.kube.PublicDBServices[readerV6]; ok {
		t.Fatal("an isolated database's read port is back on IPv6")
	}
}

// A DNS failure on a publish that is not the customer's enable must not roll
// back a ban or an allow-list.
func TestDBIPv6_ABanSucceedsWhenTheRecordsCannotBeWritten(t *testing.T) {
	h := newBannedIPv6Harness(t)
	delete(h.dns.records, isolationHost)
	h.dns.pointErr = errors.New("cloudflare answered 500")
	h.ban(t, ipv4BannedClient)
	if v4, _ := h.publicSpec(t); !v4.deny || !slices.Equal(v4.ranges, []string{ipv4BannedClient + "/32"}) {
		t.Fatalf("the ban was rolled back on IPv4: %+v", v4)
	}
	if got := h.ipv6Service(t); got.SourceRanges != nil {
		t.Fatalf("IPv6 Service %+v", got)
	}
	h.ban(t, ipv6BannedClient)
	if got := h.ipv6Service(t); !got.DenySourceRanges || !slices.Equal(got.SourceRanges, []string{ipv6BannedClient + "/128"}) {
		t.Fatalf("the IPv6 ban did not reach the Service: %+v", got)
	}
}

func TestDBIPv6_TheCustomersEnableStillFailsWhenTheRecordsCannotBeWritten(t *testing.T) {
	h := newIPv6Harness(t, true)
	h.dns.pointErr = errors.New("cloudflare answered 500")
	if _, err := h.svc.SetPublic(context.Background(), endpointProject, true); err == nil {
		t.Fatal("an enable with no records written reported success")
	}
}

func TestDBIPv6_RecordsAlreadyCorrectAreNotWrittenAgain(t *testing.T) {
	h := newIPv6Harness(t, true)
	h.open(t)
	h.dns.pointErr = errors.New("a write must not be attempted")
	if _, err := h.svc.SetPublic(context.Background(), endpointProject, true); err != nil {
		t.Fatalf("records that read back correct need no write: %v", err)
	}
}

// An isolated database whose AAAA is already gone needs no clear: a ban must
// not fail because Cloudflare cannot do a thing that is already done.
func TestDBIPv6_ABanOnAnIsolatedDatabaseSkipsAnAAAAThatIsAlreadyGone(t *testing.T) {
	h, _ := newIsolatedIPv6Harness(t)
	guardOn(h.svc, true, "cilium")
	ctx := context.Background()
	if _, err := h.isolation.Isolate(ctx, endpointProject); err != nil {
		t.Fatal(err)
	}
	h.dns.clearErr = errors.New("cloudflare answered 500")
	if _, err := h.svc.AddBan(ctx, endpointProject, testBan(t, endpointProject, ipv4BannedClient, 2)); err != nil {
		t.Fatalf("the ban failed on an AAAA that is already gone: %v", err)
	}
	spec := h.kube.PublicDBServices[endpointNamespace+"/"+publicServiceName(h.instance)]
	if !spec.DenySourceRanges || !slices.Equal(spec.SourceRanges, []string{ipv4BannedClient + "/32"}) {
		t.Fatalf("IPv4 Service %+v", spec)
	}
}

func TestDBIPv6_AnIsolatedDatabaseWhoseAAAAIsUpStillFailsClosed(t *testing.T) {
	h, _ := newIsolatedIPv6Harness(t)
	guardOn(h.svc, true, "cilium")
	h.dns.clearErr = errors.New("cloudflare answered 500")
	if err := h.pools.SetDatabaseAddressPool(context.Background(), endpointProject, domain.DBAddressPoolQuarantine); err != nil {
		t.Fatal(err)
	}
	if _, err := h.svc.AddBan(context.Background(), endpointProject, testBan(t, endpointProject, ipv4BannedClient, 2)); err == nil {
		t.Fatal("a ban went on with the AAAA still up and not clearable")
	}
}

// A record with the right address but proxied or on another TTL is rewritten:
// raw TCP over IPv6 breaks when Cloudflare proxies the name.
func TestDBIPv6_ARecordWithTheRightAddressButProxiedIsRewritten(t *testing.T) {
	for name, misconfigure := range map[string]func(*fakeHostRecords){
		"AAAA": func(f *fakeHostRecords) { f.misconfiguredAAAA = true },
		"A":    func(f *fakeHostRecords) { f.misconfiguredA = true },
	} {
		t.Run(name, func(t *testing.T) {
			h := newIPv6Harness(t, true)
			h.open(t)
			before := h.dns.points
			misconfigure(h.dns)
			if _, err := h.svc.SetPublic(context.Background(), endpointProject, true); err != nil {
				t.Fatal(err)
			}
			if h.dns.points != before+1 || h.dns.misconfiguredA || h.dns.misconfiguredAAAA {
				t.Fatalf("the proxied %s record was left as it was (writes %d -> %d)", name, before, h.dns.points)
			}
		})
	}
}

// SetPublic with the allow-list and ban flags off still takes the project's
// lease, so it cannot write the AAAA after an isolation's clear.
func TestDBIPv6_SetPublicWithTheFlagsOffSerializesWithAnInFlightIsolation(t *testing.T) {
	h := newIPv6Harness(t, true)
	release, claimed, err := h.svc.claimer.Claim(context.Background(), endpointProject, OperationIsolation)
	if err != nil || !claimed {
		t.Fatalf("setup claim: %v %v", claimed, err)
	}
	if _, err := h.svc.SetPublic(context.Background(), endpointProject, true); !errors.Is(err, ErrProjectOperationRunning) {
		t.Fatalf("SetPublic during an isolation = %v, want ErrProjectOperationRunning", err)
	}
	if len(h.kube.PublicDBServices) != 0 || len(h.dns.aaaa) != 0 {
		t.Fatalf("rendered while an isolation was in flight: %v %v", h.kube.PublicDBServices, h.dns.aaaa)
	}
	release()
	h.open(t)
}

func TestOperationLabelsNameWhatHoldsTheLease(t *testing.T) {
	h := newEndpointHarness(t, "ACTIVE")
	h.withAllowList(true)
	claimer := &onClaimClaimer{inner: newInProcessOperationClaimer()}
	h.svc.claimer = claimer
	ctx := context.Background()
	if _, err := h.svc.SetAllowedSources(ctx, endpointProject, mustAllowList(t, true)); err != nil {
		t.Fatal(err)
	}
	if _, err := h.svc.SetPublic(ctx, endpointProject, true); err != nil {
		t.Fatal(err)
	}
	want := []ProjectOperation{OperationAllowList, OperationPublicPort}
	if !slices.Equal(claimer.ops, want) {
		t.Fatalf("claimed %v, want %v", claimer.ops, want)
	}
}
