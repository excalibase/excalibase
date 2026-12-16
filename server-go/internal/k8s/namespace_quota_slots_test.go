package k8s

import "testing"

func TestNamespaceQuotaForPlan_HoldsASecondSetOfReplicas(t *testing.T) {
	plan := PlanQuotaInputs{DBInstances: 1, Apps: 3, AppMaxReplicas: 3}
	if want := DefaultNamespaceQuota.Pods + 3*(2*3+2); NamespaceQuotaForPlan(plan).Pods != want {
		t.Fatalf("pods %d, want %d", NamespaceQuotaForPlan(plan).Pods, want)
	}
}
