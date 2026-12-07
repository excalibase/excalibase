package k8s

import (
	"maps"
	"slices"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
)

const containerSelectorKey = "k8s:io.cilium.k8s.namespace.labels.excalibase.io/container"

func egressRulesOf(t *testing.T, policy *unstructured.Unstructured) []ciliumEgressRule {
	t.Helper()
	var spec ciliumPolicySpec
	if err := runtime.DefaultUnstructuredConverter.FromUnstructured(policy.Object["spec"].(map[string]interface{}), &spec); err != nil {
		t.Fatal(err)
	}
	return spec.Egress
}

func hasExactContainerSelector(rules []ciliumEgressRule, port string, want map[string]string) bool {
	for _, rule := range rules {
		if len(rule.ToPorts) == 0 || rule.ToPorts[0].Ports[0].Port != port {
			continue
		}
		for _, endpoint := range rule.ToEndpoints {
			if maps.Equal(endpoint.MatchLabels, want) && len(endpoint.MatchExpressions) == 0 {
				return true
			}
		}
	}
	return false
}

func containerDatabaseRules(rules []ciliumEgressRule, containerID string) (postgres, mysql bool) {
	for _, rule := range rules {
		for _, endpoint := range rule.ToEndpoints {
			if got, ok := endpoint.MatchLabels[containerSelectorKey]; !ok || got != containerID || len(rule.ToPorts) == 0 {
				continue
			}
			switch rule.ToPorts[0].Ports[0].Port {
			case "5432":
				postgres = true
			case "3306":
				mysql = true
			}
		}
	}
	return postgres, mysql
}

func TestAppEgressSelectsEveryDatabaseOfItsContainerByLabel(t *testing.T) {
	app := fullApp()
	policy, err := buildAppEgressPolicy("org1-prj-aaaa", app, nil, EdgePeer{}, testContainerID)
	if err != nil {
		t.Fatal(err)
	}
	rules := egressRulesOf(t, policy)
	postgres, mysql := containerDatabaseRules(rules, testContainerID)
	if !postgres || !mysql {
		t.Errorf("want postgres and mysql rules selecting container %s, got postgres=%v mysql=%v", testContainerID, postgres, mysql)
	}
	for port, pods := range map[string]map[string]string{"5432": databasePodLabels(), "3306": mysqlPodLabels()} {
		want := map[string]string{containerSelectorKey: testContainerID}
		maps.Copy(want, pods)
		if !hasExactContainerSelector(rules, port, want) {
			t.Errorf("port %s: the selector must be exactly %v", port, want)
		}
	}
	if other, _ := containerDatabaseRules(rules, otherContainerID); other {
		t.Error("an app must never be allowed another project's databases")
	}
}

func TestAppEgressToContainerDatabasesIsByIdentityNotAddress(t *testing.T) {
	rule := appContainerDatabaseRule(testContainerID, databasePodLabels(), postgresPortNumber)
	if len(rule.ToCIDRSet) != 0 || len(rule.ToEntities) != 0 {
		t.Errorf("the allow must name pods by identity: a CIDR rule never matches a pod in the cluster: %+v", rule)
	}
}

func TestPreviewAppGetsNoContainerDatabaseRule(t *testing.T) {
	app := fullApp()
	app.PreviewOf = "app-parent"
	policy, err := buildAppEgressPolicy("org1-prj-aaaa", app, nil, EdgePeer{}, testContainerID)
	if err != nil {
		t.Fatal(err)
	}
	if postgres, mysql := containerDatabaseRules(egressRulesOf(t, policy), testContainerID); postgres || mysql {
		t.Error("a preview runs unreviewed code and must reach no database of the container")
	}
}

func TestAppEgressWithoutContainerKeepsTodaysRules(t *testing.T) {
	app := fullApp()
	policy, err := buildAppEgressPolicy("org1-proj-1", app, nil, EdgePeer{}, "")
	if err != nil {
		t.Fatal(err)
	}
	postgres, mysql := containerDatabaseRules(egressRulesOf(t, policy), "")
	if postgres || mysql {
		t.Error("no container, no container rule: the legacy own-namespace rule stays the only one")
	}
}

func TestAppWithoutDatabaseReferenceGetsNoContainerDatabaseRule(t *testing.T) {
	app := minimalApp()
	policy, err := buildAppEgressPolicy("org1-prj-aaaa", app, nil, EdgePeer{}, testContainerID)
	if err != nil {
		t.Fatal(err)
	}
	if postgres, mysql := containerDatabaseRules(egressRulesOf(t, policy), testContainerID); postgres || mysql {
		t.Error("an app that references no database reaches none")
	}
}

// containerRulesOf are the rules that name a database of containerID, keyed by the pods they select.
func containerRulesOf(rules []ciliumEgressRule, containerID string) []ciliumEgressRule {
	var found []ciliumEgressRule
	for _, rule := range rules {
		for _, endpoint := range rule.ToEndpoints {
			if _, ok := endpoint.MatchLabels[containerSelectorKey]; ok && endpoint.MatchLabels[containerSelectorKey] == containerID {
				found = append(found, rule)
				break
			}
		}
	}
	return found
}

// assertExactContainerRules: one rule per database kind, each opening exactly its ports and nothing by address.
func assertExactContainerRules(t *testing.T, rules []ciliumEgressRule, containerID string) {
	t.Helper()
	found := containerRulesOf(rules, containerID)
	if len(found) != 2 {
		t.Fatalf("want a Postgres and a MySQL rule for %s, got %+v", containerID, found)
	}
	postgres := map[string]string{containerSelectorKey: containerID}
	maps.Copy(postgres, databasePodLabels())
	mysql := map[string]string{containerSelectorKey: containerID}
	maps.Copy(mysql, mysqlPodLabels())
	for _, rule := range found {
		assertNoAddressPeers(t, rule)
		if len(rule.ToEndpoints) != 1 || len(rule.ToEndpoints[0].MatchExpressions) != 0 {
			t.Errorf("a container rule names one pod selector and nothing else, got %+v", rule.ToEndpoints)
			continue
		}
		switch labels := rule.ToEndpoints[0].MatchLabels; {
		case maps.Equal(labels, postgres):
			assertPorts(t, "container postgres", rule.ToPorts, ciliumPort{Port: "5432", Protocol: "TCP"}, ciliumPort{Port: "10260", Protocol: "TCP"})
		case maps.Equal(labels, mysql):
			assertPorts(t, "container mysql", rule.ToPorts, ciliumPort{Port: "3306", Protocol: "TCP"})
		default:
			t.Errorf("a container rule selects pods that are not a database: %v", labels)
		}
	}
}

// A database in another namespace of the container may be DocumentDB, whose clients speak to the gateway on 10260.
func TestContainerDatabaseRulesOpenExactlyTheDatabasePorts(t *testing.T) {
	policy, err := buildAppEgressPolicy("org1-prj-aaaa", fullApp(), nil, EdgePeer{}, testContainerID)
	if err != nil {
		t.Fatal(err)
	}
	assertExactContainerRules(t, egressRulesOf(t, policy), testContainerID)
}

// A tunnel connector fronts the project's databases (EXC-926), so it reaches every one of its container.
func TestTunnelReachesEveryDatabaseOfItsContainer(t *testing.T) {
	options := testRenderOptions
	options.ContainerID = testContainerID
	spec := egressSpec(t, renderTunnel(t, options))
	assertExactContainerRules(t, spec.Egress, testContainerID)
	if other := containerRulesOf(spec.Egress, otherContainerID); len(other) != 0 {
		t.Errorf("a tunnel must never reach another project's databases: %+v", other)
	}
	for _, rule := range spec.Egress {
		if slices.Contains(rule.ToEntities, worldEntity) {
			t.Errorf("the connector must not reach the internet at large: %+v", rule)
		}
	}
}

func TestPreviewTunnelGetsNoContainerDatabaseRule(t *testing.T) {
	app := tunnelApp()
	app.PreviewOf = "app-parent"
	policy, err := buildAppEgressPolicy(testNamespace, app, nil, EdgePeer{}, testContainerID)
	if err != nil {
		t.Fatal(err)
	}
	if found := containerRulesOf(egressRulesOf(t, policy), testContainerID); len(found) != 0 {
		t.Errorf("a preview runs unreviewed code and must reach no database of the container: %+v", found)
	}
}
