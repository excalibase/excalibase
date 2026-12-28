package k8s

import (
	"context"
	"errors"
	"reflect"
	"strconv"
	"testing"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	ktesting "k8s.io/client-go/testing"
)

const ownAPIHost = "api.example.com:443"

func ownAPISpec() DenoRuntimeSpec {
	return DenoRuntimeSpec{Image: egressImage, RuntimeSecret: "s", CiliumFQDN: true, Edge: testEdge, PlatformHosts: []string{ownAPIHost}}
}

func fqdnRules(spec ciliumPolicySpec) []ciliumEgressRule {
	var out []ciliumEgressRule
	for _, rule := range spec.Egress {
		if len(rule.ToFQDNs) > 0 {
			out = append(out, rule)
		}
	}
	return out
}

func ownAPIRule(names ...string) []ciliumEgressRule {
	selectors := make([]ciliumFQDNSelector, 0, len(names))
	for _, name := range names {
		selectors = append(selectors, ciliumFQDNSelector{MatchName: name})
	}
	return []ciliumEgressRule{{ToFQDNs: selectors, ToPorts: tcpPortRule(443)}}
}

func ensureOwnAPI(t *testing.T, c *Client, spec DenoRuntimeSpec) ciliumPolicySpec {
	t.Helper()
	if err := c.EnsureDenoRuntime(context.Background(), egressNS, spec); err != nil {
		t.Fatal(err)
	}
	return denoCiliumPolicy(t, c)
}

// An API name that resolves outside the cluster is reached through its name rule alone: exact host, port 443.
func TestDenoCiliumFenceOpensTheOwnAPIWithAnEmptyList(t *testing.T) {
	spec := ownAPISpec()
	spec.ExtraDenyCIDRs = []string{"203.0.113.0/24"}
	got := ensureOwnAPI(t, newFakeClient(), spec)

	if rules := fqdnRules(got); !reflect.DeepEqual(rules, ownAPIRule("api.example.com")) {
		t.Fatalf("name rules = %+v", rules)
	}
	for _, rule := range got.Egress {
		if len(rule.ToCIDRSet) != 0 || (len(rule.ToEntities) != 0 && !reflect.DeepEqual(rule.ToEntities, []string{remoteNodeEntity})) {
			t.Errorf("nothing else may open, got %+v", rule)
		}
	}
	want := appDeniedRangesRule(spec.ExtraDenyCIDRs)
	if !reflect.DeepEqual(got.EgressDeny, []ciliumEgressRule{want}) {
		t.Fatalf("a name resolving into a denied range must stay closed, deny = %+v", got.EgressDeny)
	}
}

func TestDenoCiliumFenceOwnAPIBesideTheList(t *testing.T) {
	full := []string{ownAPIHost}
	fullNames := []string{"api.example.com"}
	for i := range 40 {
		name := "h" + strconv.Itoa(100+i) + ".example.org"
		full, fullNames = append(full, name+":443"), append(fullNames, name)
	}
	cases := map[string]struct {
		list []string
		want []string
	}{
		"the same host is listed once": {[]string{ownAPIHost}, []string{"api.example.com"}},
		"another host keeps its rule":  {[]string{"b.example.com:443"}, []string{"api.example.com", "b.example.com"}},
		"a long list keeps the API":    {full, fullNames},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			spec := ownAPISpec()
			spec.AllowedHosts = tc.list
			if rules := fqdnRules(ensureOwnAPI(t, newFakeClient(), spec)); !reflect.DeepEqual(rules, ownAPIRule(tc.want...)) {
				t.Fatalf("name rules = %+v", rules)
			}
		})
	}
}

// No API host, or one that is not served on 443, adds no rule.
func TestDenoCiliumFenceOwnAPINeedsAHostOn443(t *testing.T) {
	for name, hosts := range map[string][]string{"none": nil, "http": {"api.example.com:80"}, "other port": {"api.example.com:8443"}} {
		t.Run(name, func(t *testing.T) {
			spec := ownAPISpec()
			spec.PlatformHosts = hosts
			if rules := fqdnRules(ensureOwnAPI(t, newFakeClient(), spec)); len(rules) != 0 {
				t.Fatalf("name rules = %+v", rules)
			}
		})
	}
}

// writeOldFence leaves the runtime with the policy an older provisioning rendered: the project's list only.
func writeOldFence(t *testing.T, c *Client) {
	t.Helper()
	old, err := buildDenoCiliumEgressPolicy(egressNS, nil, testEdge, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.applyCiliumPolicy(context.Background(), egressNS, old, "old fence"); err != nil {
		t.Fatal(err)
	}
}

func TestARuntimeMadeBeforeGetsTheOwnAPIRuleWithoutANewPod(t *testing.T) {
	c := newFakeClient()
	ensureOwnAPI(t, c, ownAPISpec())
	writeOldFence(t, c)
	before := denoDeployment(t, c)

	if rules := fqdnRules(ensureOwnAPI(t, c, ownAPISpec())); !reflect.DeepEqual(rules, ownAPIRule("api.example.com")) {
		t.Fatalf("name rules = %+v", rules)
	}
	if after := denoDeployment(t, c); !reflect.DeepEqual(before.Spec.Template, after.Spec.Template) {
		t.Fatal("the rule alone must not replace the runtime's pod")
	}
}

func TestAStoppedRuntimeGetsTheOwnAPIRuleWhenStartedAgain(t *testing.T) {
	c := newFakeClient()
	ensureOwnAPI(t, c, ownAPISpec())
	writeOldFence(t, c)
	if err := c.WithdrawProjectWorkloads(context.Background(), egressNS, WithdrawOptions{}); err != nil {
		t.Fatal(err)
	}
	if rules := fqdnRules(ensureOwnAPI(t, c, ownAPISpec())); !reflect.DeepEqual(rules, ownAPIRule("api.example.com")) {
		t.Fatalf("name rules = %+v", rules)
	}
	if replicas := denoDeployment(t, c).Spec.Replicas; replicas == nil || *replicas == 0 {
		t.Fatal("the runtime must run again")
	}
}

// A write the cluster refuses is an error, leaves the narrower fence, and the next ensure finishes the job.
func TestAnOwnAPIRuleThatCannotBeWrittenFailsAndIsWrittenNextTime(t *testing.T) {
	c := newFakeClient()
	ensureOwnAPI(t, c, ownAPISpec())
	writeOldFence(t, c)
	fake := c.dynamicClient.(*dynamicfake.FakeDynamicClient)
	chain := fake.ReactionChain
	fake.PrependReactor("update", "ciliumnetworkpolicies", failReactor("no space left"))

	if err := c.EnsureDenoRuntime(context.Background(), egressNS, ownAPISpec()); err == nil {
		t.Fatal("a fence that was not written must be an error")
	}
	if rules := fqdnRules(denoCiliumPolicy(t, c)); len(rules) != 0 {
		t.Fatalf("the old fence must stand, got %+v", rules)
	}
	fake.ReactionChain = chain
	if rules := fqdnRules(ensureOwnAPI(t, c, ownAPISpec())); !reflect.DeepEqual(rules, ownAPIRule("api.example.com")) {
		t.Fatalf("name rules = %+v", rules)
	}
}

// Two replicas at the same moment: the one whose policy write lost reads again and writes the rule.
func TestAnOwnAPIRuleWrittenByTwoAtOnceIsRetried(t *testing.T) {
	c := newFakeClient()
	ensureOwnAPI(t, c, ownAPISpec())
	writeOldFence(t, c)
	lost := 0
	c.dynamicClient.(*dynamicfake.FakeDynamicClient).PrependReactor("update", "ciliumnetworkpolicies",
		func(ktesting.Action) (bool, runtime.Object, error) {
			if lost > 0 {
				return false, nil, nil
			}
			lost++
			return true, nil, apierrors.NewConflict(CiliumNetworkPolicyGVR.GroupResource(), denoEgressPolicyName, errors.New("changed"))
		})
	if rules := fqdnRules(ensureOwnAPI(t, c, ownAPISpec())); lost != 1 || !reflect.DeepEqual(rules, ownAPIRule("api.example.com")) {
		t.Fatalf("lost writes = %d, name rules = %+v", lost, rules)
	}
}
