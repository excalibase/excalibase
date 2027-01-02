package handler

import "github.com/excalibase/provisioning-poc/internal/edgefn"

// deployRequestFor is the single place a runtime deploy payload is assembled,
// so first deploy, secret-triggered redeploy and cold-start replay all ship
// byte-identical bundles.
//
// allowedHosts is the project's effective egress allowlist (EXC-348); the
// runtime grants the worker `net` access to exactly these hosts.
func deployRequestFor(fn *edgefn.Function, code string, env map[string]string, allowedHosts []string) edgefn.DeployRequest {
	return edgefn.DeployRequest{ID: fn.RuntimeID(), Code: code, Secrets: env, AllowedHosts: allowedHosts}
}
