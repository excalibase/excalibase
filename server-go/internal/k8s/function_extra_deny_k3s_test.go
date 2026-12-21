//go:build live

package k8s

import (
	"context"
	"testing"
	"time"
)

// A customer's own name can point at one of the install's servers. Here the "server" is a public address this
// environment can reach (the name one.one.one.one), listed as the install's own range: the allowlisted name must
// stop answering under both fences once the list is in, and answer again without it (the control, so the refusal is
// the list's and not DNS, a port or another policy). The list reaches a live fence the way a reconcile applies it.
//
// Run with: go test ./internal/k8s/ -tags=live -run TestK3sCiliumFunctionFenceDeniesTheInstallRanges -v -count=1 -timeout 40m
func TestK3sCiliumFunctionFenceDeniesTheInstallRanges(t *testing.T) {
	lab := &egressLab{ctx: context.Background()}
	lab.startCiliumCluster(t)
	lab.createProjectNamespaces(t, map[string]string{egressNamespaceA: "org1"})
	runPod(lab.ctx, t, lab.cs, egressNamespaceA, edgeClientFunction, map[string]string{"app": denoRuntimeName}, []string{"/bin/sleep", "3600"})
	if lab.connect(edgeClientFunction, "one.one.one.one:443") != nil {
		t.Skip("no outbound internet in this environment")
	}
	const named = "one.one.one.one:443"
	allowlist := []string{named}
	installRanges := []string{"1.1.1.0/24", "1.0.0.0/24"}

	for _, mode := range []struct {
		name   string
		cilium bool
	}{{"NetworkPolicy fence", false}, {"Cilium fence", true}} {
		t.Run(mode.name, func(t *testing.T) {
			lab.applyFunctionFence(t, DenoRuntimeSpec{AllowedHosts: allowlist, CiliumFQDN: mode.cilium})
			eventually(t, "control: the allowlisted name answers without the list", time.Minute, func() bool { return lab.connect(edgeClientFunction, named) == nil })
			lab.applyFunctionFence(t, DenoRuntimeSpec{AllowedHosts: allowlist, CiliumFQDN: mode.cilium, ExtraDenyCIDRs: installRanges})
			refusedFor(t, "the allowlisted name that points at the install's range", func() error { return lab.connect(edgeClientFunction, named) })
			lab.applyFunctionFence(t, DenoRuntimeSpec{AllowedHosts: allowlist, CiliumFQDN: mode.cilium})
			eventually(t, "the name answers again once the list is taken out", time.Minute, func() bool { return lab.connect(edgeClientFunction, named) == nil })
		})
	}
}
