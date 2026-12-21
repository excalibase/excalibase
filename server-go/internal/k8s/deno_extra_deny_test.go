package k8s

import (
	"context"
	"reflect"
	"testing"
)

// The install's own off-cluster addresses (nodes, load balancers), as APP_EGRESS_EXTRA_DENY_CIDRS names them.
var installRanges = []string{"198.51.100.7/32", "203.0.113.0/24"}

func ciliumDeniedCIDRs(spec ciliumPolicySpec) []string {
	var out []string
	for _, rule := range spec.EgressDeny {
		for _, cidr := range rule.ToCIDRSet {
			out = append(out, cidr.CIDR)
		}
	}
	return out
}

func TestDenoNetworkPolicyExceptsTheInstallRanges(t *testing.T) {
	spec := DenoRuntimeSpec{AllowedHosts: []string{"a.example.com"}, ExtraDenyCIDRs: installRanges}
	rules := internetRules(buildDenoEgressPolicy(egressNS, spec.AllowedHosts, spec.Edge, spec.ExtraDenyCIDRs))
	if len(rules) != 1 {
		t.Fatalf("want one internet rule, got %d", len(rules))
	}
	except := rules[0].To[0].IPBlock.Except
	for _, want := range append([]string{"10.0.0.0/8", "169.254.0.0/16"}, installRanges...) {
		if !hasCIDR(except, want) {
			t.Errorf("the internet rule must except %s, got %v", want, except)
		}
	}
}

func TestDenoNetworkPolicyWithoutTheListExceptsOnlyThePrivateRanges(t *testing.T) {
	rules := internetRules(buildDenoEgressPolicy(egressNS, []string{"a.example.com"}, EdgePeer{}, nil))
	if got := rules[0].To[0].IPBlock.Except; !reflect.DeepEqual(got, privateRanges) {
		t.Fatalf("except = %v, want the private ranges alone", got)
	}
}

func TestDenoNetworkPolicyDoesNotShareTheFixedRangesWithTheList(t *testing.T) {
	buildDenoEgressPolicy(egressNS, []string{"a.example.com"}, EdgePeer{}, installRanges)
	if len(privateRanges) != 7 {
		t.Fatalf("building a policy changed the shared private ranges: %v", privateRanges)
	}
}

func TestDenoCiliumFenceDeniesTheInstallRanges(t *testing.T) {
	policy, err := buildDenoCiliumEgressPolicy(egressNS, []string{"a.example.com"}, EdgePeer{}, installRanges)
	if err != nil {
		t.Fatal(err)
	}
	denied := ciliumDeniedCIDRs(denoCiliumSpec(t, policy))
	for _, want := range append([]string{"10.0.0.0/8", "169.254.0.0/16"}, installRanges...) {
		if !hasCIDR(denied, want) {
			t.Errorf("the Cilium fence must deny %s, got %v", want, denied)
		}
	}
}

func TestDenoCiliumFenceWithoutTheListDeniesOnlyTheFixedRanges(t *testing.T) {
	policy, err := buildDenoCiliumEgressPolicy(egressNS, nil, EdgePeer{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := len(ciliumDeniedCIDRs(denoCiliumSpec(t, policy))), len(appDeniedRanges); got != want {
		t.Fatalf("denied %d ranges, want %d", got, want)
	}
}

// A runtime made before the list was configured takes it on its next ensure, the way the startup reconcile reaches it.
func TestEnsureDenoRuntimeAddsTheInstallRangesToAnExistingNetworkPolicy(t *testing.T) {
	c := newFakeClient()
	ctx := context.Background()
	spec := DenoRuntimeSpec{Image: egressImage, RuntimeSecret: "s", AllowedHosts: []string{"a.example.com"}}
	if err := c.EnsureDenoRuntime(ctx, egressNS, spec); err != nil {
		t.Fatal(err)
	}
	if hasCIDR(internetRules(denoEgressPolicy(t, c))[0].To[0].IPBlock.Except, installRanges[0]) {
		t.Fatal("precondition: the old policy lacks the list")
	}
	spec.ExtraDenyCIDRs = installRanges
	if err := c.EnsureDenoRuntime(ctx, egressNS, spec); err != nil {
		t.Fatal(err)
	}
	if !hasCIDR(internetRules(denoEgressPolicy(t, c))[0].To[0].IPBlock.Except, installRanges[0]) {
		t.Fatal("an existing runtime's policy must take the list on its next ensure")
	}
}

func TestEnsureDenoRuntimeAddsTheInstallRangesToAnExistingCiliumFence(t *testing.T) {
	c := newFakeClient()
	ctx := context.Background()
	spec := DenoRuntimeSpec{Image: egressImage, RuntimeSecret: "s", AllowedHosts: []string{"a.example.com"}, CiliumFQDN: true}
	if err := c.EnsureDenoRuntime(ctx, egressNS, spec); err != nil {
		t.Fatal(err)
	}
	if hasCIDR(ciliumDeniedCIDRs(denoCiliumPolicy(t, c)), installRanges[0]) {
		t.Fatal("precondition: the old fence lacks the list")
	}
	spec.ExtraDenyCIDRs = installRanges
	if err := c.EnsureDenoRuntime(ctx, egressNS, spec); err != nil {
		t.Fatal(err)
	}
	if !hasCIDR(ciliumDeniedCIDRs(denoCiliumPolicy(t, c)), installRanges[0]) {
		t.Fatal("an existing runtime's Cilium fence must take the list on its next ensure")
	}
}
