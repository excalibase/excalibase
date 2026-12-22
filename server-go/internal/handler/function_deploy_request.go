package handler

import "github.com/excalibase/provisioning-poc/internal/edgefn"

// deployRequestFor is the single place a runtime deploy payload is assembled,
// so first deploy, secret-triggered redeploy and cold-start replay all ship
// byte-identical bundles.
//
// Phase 5b: the function's captured SchemaJSON is injected as a preamble.
// Nothing in the runtime reads it since ctx.db was removed (EXC-625); it
// stays until the deploy-time schema capture goes. json.RawMessage is
// verbatim JSON, so embedding it as a JS object literal is safe.
//
// allowedHosts is the project's effective egress allowlist (EXC-348); the
// runtime grants the worker `net` access to exactly these hosts.
func deployRequestFor(fn *edgefn.Function, code string, env map[string]string, allowedHosts []string) edgefn.DeployRequest {
	if len(fn.SchemaJSON) > 0 {
		code = "globalThis.__excalibase_function_metadata = { schemaJson: " +
			string(fn.SchemaJSON) + " };\n" + code
	}
	return edgefn.DeployRequest{ID: fn.RuntimeID(), Code: code, Secrets: env, AllowedHosts: allowedHosts}
}
