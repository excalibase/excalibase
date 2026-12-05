package k8s

import (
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
	if other, _ := containerDatabaseRules(rules, otherContainerID); other {
		t.Error("an app must never be allowed another project's databases")
	}
}

func TestAppEgressToContainerDatabasesIsByIdentityNotAddress(t *testing.T) {
	rule := appContainerDatabaseRule(testContainerID, databasePodLabels(), postgresPortNumber)
	if len(rule.ToCIDRSet) != 0 || len(rule.ToEntities) != 0 {
		t.Errorf("the allow must name pods, not addresses (the denied ranges cover 10/8): %+v", rule)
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
