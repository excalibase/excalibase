package service

import (
	"context"
	"slices"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
)

func (h *endpointHarness) everyNodeSpec(t *testing.T) k8s.PublicDBServiceSpec {
	t.Helper()
	spec, ok := h.kube.PublicDBServices[endpointNamespace+"/"+domain.DBEndpointServiceName(domain.NewInfraNames(endpointProject))]
	if !ok {
		t.Fatal("no public Service")
	}
	return spec
}

func openListed(t *testing.T, h *endpointHarness, sources ...string) {
	t.Helper()
	ctx := context.Background()
	if _, err := h.svc.SetAllowedSources(ctx, endpointProject, mustAllowList(t, false, sources...)); err != nil {
		t.Fatalf("SetAllowedSources: %v", err)
	}
	if _, err := h.svc.SetPublic(ctx, endpointProject, true); err != nil {
		t.Fatalf("SetPublic: %v", err)
	}
}

func TestEveryNodeAnswersThePublicPortWithTheListStillOn(t *testing.T) {
	h := newEndpointHarness(t, "ACTIVE")
	h.withAllowList(true)
	h.svc.everyNode = true

	openListed(t, h, "198.51.100.0/24")

	spec := h.everyNodeSpec(t)
	if spec.NodePort != spec.Port || spec.NoNodePorts {
		t.Errorf("node port %d (port %d), noNodePorts %v: every node must answer the public port", spec.NodePort, spec.Port, spec.NoNodePorts)
	}
	if !slices.Equal(spec.SourceRanges, []string{"198.51.100.0/24"}) {
		t.Errorf("source ranges = %v", spec.SourceRanges)
	}
}

func TestOneNodeAnswersWithoutTheSetting(t *testing.T) {
	h := newEndpointHarness(t, "ACTIVE")
	h.withAllowList(true)

	openListed(t, h, "198.51.100.0/24")

	if spec := h.everyNodeSpec(t); spec.NodePort != 0 || !spec.NoNodePorts {
		t.Errorf("node port %d, noNodePorts %v: want the Service as before", spec.NodePort, spec.NoNodePorts)
	}
}

// The IPv6 Service carries the same public port; one node port cannot be two Services'.
func TestTheIPv6ServiceTakesNoNodePort(t *testing.T) {
	h := newEndpointHarness(t, "ACTIVE")
	h.svc.everyNode = true
	spec := k8s.PublicDBServiceSpec{Name: "v6", Port: 30001, IPv6Address: "2001:db8::1", NoNodePorts: true}

	got := h.svc.onEveryNode(spec)

	if got.NodePort != 0 || !got.NoNodePorts {
		t.Errorf("node port %d, noNodePorts %v", got.NodePort, got.NoNodePorts)
	}
}

func TestResyncPutsOpenDatabasesOnEveryNode(t *testing.T) {
	h := newEndpointHarness(t, "ACTIVE")
	h.withAllowList(true)
	openListed(t, h, "198.51.100.0/24")
	h.svc.everyNode = true

	if err := h.svc.ResyncPublicServices(context.Background()); err != nil {
		t.Fatalf("ResyncPublicServices: %v", err)
	}

	if spec := h.everyNodeSpec(t); spec.NodePort != spec.Port {
		t.Errorf("node port %d, want %d", spec.NodePort, spec.Port)
	}
}

func TestResyncOpensNothingThatIsClosed(t *testing.T) {
	h := newEndpointHarness(t, "ACTIVE")
	h.svc.everyNode = true

	if err := h.svc.ResyncPublicServices(context.Background()); err != nil {
		t.Fatalf("ResyncPublicServices: %v", err)
	}

	if h.serviceExists(t) {
		t.Fatal("a project that never opened its port got a Service")
	}
}
