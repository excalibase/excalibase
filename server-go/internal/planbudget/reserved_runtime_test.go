package planbudget_test

import (
	"testing"

	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/planbudget"
)

// The budget, which is also the bill, holds what the runtime is rendered with, plan by plan. A Free runtime is the one
// exception: it may use 192Mi so that one function can call another, and is still counted at 128Mi (EXC-1318).
func TestTheBudgetHoldsTheLimitsTheFunctionsRuntimeRunsUnder(t *testing.T) {
	for _, tier := range []string{"FREE", "STANDARD", "ENTERPRISE"} {
		nanoCPUs, memory := k8s.DenoTierLimits(tier)
		if tier == "FREE" {
			memory = 128 << 20
		}
		got := planbudget.ReservedFunctions(tier)
		if got.MemoryBytes != memory || got.CPUMilli != nanoCPUs/1_000_000 {
			t.Errorf("%s: budget holds %+v, want %d mCPU and %d bytes", tier, got, nanoCPUs/1_000_000, memory)
		}
	}
}
