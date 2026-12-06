package k8s

import "testing"

func TestNamespaceQuotaForPlan_TwoSlotsHoldASecondSetOfReplicas(t *testing.T) {
	plan := PlanQuotaInputs{DBInstances: 1, Apps: 3, AppMaxReplicas: 3}
	one := NamespaceQuotaForPlan(plan).Pods
	plan.TwoSlots = true
	two := NamespaceQuotaForPlan(plan).Pods
	if want := DefaultNamespaceQuota.Pods + 3*(2*3+2); two != want {
		t.Fatalf("pods %d, want %d", two, want)
	}
	if two-one != 3*3 {
		t.Errorf("two slots add %d pods, want one more set of replicas per app (9)", two-one)
	}
}
