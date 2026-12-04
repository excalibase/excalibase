package service

import (
	"context"
	"slices"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/k8s"
)

const bannedClient = "203.0.113.7"

func newGuardedReadHarness(t *testing.T) *readHarness {
	t.Helper()
	h := newReadHarness(t, 3, true)
	guardOn(h.svc, true, "cilium")
	return h
}

func (h *readHarness) readerSpec() k8s.PublicDBServiceSpec {
	return h.kube.PublicDBServices[readerServiceKey()]
}

func (h *readHarness) ban(t *testing.T, cidr string) {
	t.Helper()
	if _, err := h.svc.AddBan(context.Background(), endpointProject, testBan(t, endpointProject, cidr, 2)); err != nil {
		t.Fatalf("AddBan: %v", err)
	}
}

func TestABanReachesAnOpenReadPort(t *testing.T) {
	h := newGuardedReadHarness(t)
	h.openPublic(t)
	h.enable(t)
	h.ban(t, bannedClient)

	got := h.readerSpec()
	if !slices.Equal(got.SourceRanges, []string{bannedClient + "/32"}) || !got.DenySourceRanges || !got.NoNodePorts {
		t.Fatalf("reader Service %+v: a banned address must be refused on the read port too", got)
	}
}

func TestAReadPortOpenedAfterABanStartsWithIt(t *testing.T) {
	h := newGuardedReadHarness(t)
	h.openPublic(t)
	h.ban(t, bannedClient)
	h.enable(t)

	got := h.readerSpec()
	if !slices.Equal(got.SourceRanges, []string{bannedClient + "/32"}) || !got.DenySourceRanges {
		t.Fatalf("reader Service %+v: opened without the ban", got)
	}
}

func TestLiftingTheLastBanClearsTheReadPortToo(t *testing.T) {
	h := newGuardedReadHarness(t)
	h.openPublic(t)
	h.enable(t)
	h.ban(t, bannedClient)
	if _, err := h.svc.RemoveBan(context.Background(), endpointProject, bannedClient+"/32"); err != nil {
		t.Fatalf("RemoveBan: %v", err)
	}
	if got := h.readerSpec(); got.SourceRanges != nil || got.DenySourceRanges {
		t.Fatalf("reader Service %+v: still refusing a lifted ban", got)
	}
}

func TestAllowListReachesTheReadPort(t *testing.T) {
	h := newReadHarness(t, 3, true)
	h.withAllowList(true)
	ctx := context.Background()
	if _, err := h.svc.SetAllowedSources(ctx, endpointProject, mustAllowList(t, true)); err != nil {
		t.Fatalf("choose any: %v", err)
	}
	h.openPublic(t)
	h.enable(t)
	if _, err := h.svc.SetAllowedSources(ctx, endpointProject, mustAllowList(t, false, "198.51.100.0/24")); err != nil {
		t.Fatalf("SetAllowedSources: %v", err)
	}
	got := h.readerSpec()
	if !slices.Equal(got.SourceRanges, []string{"198.51.100.0/24"}) || got.DenySourceRanges {
		t.Fatalf("reader Service %+v: a listed project's read port stayed open to everyone", got)
	}
}

func TestAReadPortWithTheFlagOffIsNotRepublishedByABan(t *testing.T) {
	h := newGuardedReadHarness(t)
	h.openPublic(t)
	h.enable(t)
	h.reader.flags = features.NewStatic()
	h.ban(t, bannedClient)
	if _, ok := h.kube.PublicDBServices[readerServiceKey()]; ok {
		if got := h.readerSpec(); got.DenySourceRanges {
			t.Fatalf("reader Service %+v: a ban touched a read port the flag no longer offers", got)
		}
	}
}

func TestABanSurvivesAPauseAndResumeOfTheReadPort(t *testing.T) {
	h := newGuardedReadHarness(t)
	h.openPublic(t)
	h.enable(t)
	h.ban(t, bannedClient)
	ctx, inst := context.Background(), h.instance
	if err := h.reader.Withdraw(ctx, inst); err != nil {
		t.Fatalf("Withdraw: %v", err)
	}
	if err := h.reader.Publish(ctx, inst); err != nil {
		t.Fatalf("Publish: %v", err)
	}
	if got := h.readerSpec(); !got.DenySourceRanges || !slices.Equal(got.SourceRanges, []string{bannedClient + "/32"}) {
		t.Fatalf("reader Service %+v: a resume reopened the read port to a banned address", got)
	}
}

func TestABanIsReadBackFromTheReadPort(t *testing.T) {
	h := newGuardedReadHarness(t)
	h.openPublic(t)
	h.enable(t)
	h.ban(t, bannedClient)
	readerName := endpointNamespace + "/" + domain.DBReadAddressServiceName(domain.NewInfraNames(endpointProject), domain.PostgreSQL)
	for _, call := range []string{"PublicDBServiceSourceRanges:" + readerName, "PublicDBServiceSourceDeny:" + readerName} {
		if !slices.Contains(h.kube.Calls, call) {
			t.Errorf("the reader Service was never read back with %s", call)
		}
	}
}
