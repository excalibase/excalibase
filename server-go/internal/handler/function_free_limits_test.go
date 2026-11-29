package handler

import (
	"testing"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/edgefn"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/freelimits"
	"github.com/excalibase/provisioning-poc/internal/k8s"
)

func TestAFunctionRuntimeOfAFreeProjectIsSpecifiedWithTheFreeCap(t *testing.T) {
	h := NewFunctionHandler(edgefn.NewFunctionStore(t.TempDir()), nil, nil, &inMemoryInstanceStore{}, nil, "")
	h.SetK8sClient(k8s.NewMockClient(), testDenoImage, "master")
	table := config.FreeLimitsConfig{Free: config.PlanLimits{EgressBitsPerSecond: 1_000_000}}
	h.SetFreeLimits(freelimits.New(features.NewStatic(features.FreeLimits), table, nil))
	if got := h.denoRuntimeSpecFor("proj_a").EgressBitsPerSecond; got != 1_000_000 {
		t.Errorf("cap %d", got)
	}
}

func TestAFunctionRuntimeIsNotCappedWhileTheFlagIsOff(t *testing.T) {
	h := NewFunctionHandler(edgefn.NewFunctionStore(t.TempDir()), nil, nil, &inMemoryInstanceStore{}, nil, "")
	h.SetK8sClient(k8s.NewMockClient(), testDenoImage, "master")
	table := config.FreeLimitsConfig{Free: config.PlanLimits{EgressBitsPerSecond: 1_000_000}}
	h.SetFreeLimits(freelimits.New(features.NewStatic(), table, nil))
	if got := h.denoRuntimeSpecFor("proj_a").EgressBitsPerSecond; got != 0 {
		t.Errorf("cap %d", got)
	}
}
