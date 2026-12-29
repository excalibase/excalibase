package planbudget_test

import (
	"testing"

	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/planbudget"
)

// The budget holds what the runtime is rendered with, plan by plan.
func TestTheBudgetHoldsTheLimitsTheFunctionsRuntimeRunsUnder(t *testing.T) {
	for _, tier := range []string{"FREE", "STANDARD", "ENTERPRISE"} {
		nanoCPUs, memory := k8s.DenoTierLimits(tier)
		got := planbudget.ReservedFunctions(tier)
		if got.MemoryBytes != memory || got.CPUMilli != nanoCPUs/1_000_000 {
			t.Errorf("%s: budget holds %+v, the runtime runs with %d mCPU and %d bytes", tier, got, nanoCPUs/1_000_000, memory)
		}
	}
}
