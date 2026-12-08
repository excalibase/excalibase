package iam

import (
	"strings"

	"github.com/excalibase/provisioning-poc/internal/authz"
)

// oracleDenies says whether a one-statement spec denies the request, written
// from the rules in the plan and sharing no code with the package.
func oracleDenies(one spec, action authz.Action, resource string) bool {
	st := one.statements[0]
	return st.Effect == Deny && oracleScope(one.scope, resource) &&
		oracleAny(st.Actions, func(p string) bool { return oracleAction(p, string(action)) }) &&
		oracleAny(st.Resources, func(p string) bool { return oracleResource(p, resource) })
}

func oracleAny(patterns []string, match func(string) bool) bool {
	for _, pattern := range patterns {
		if match(pattern) {
			return true
		}
	}
	return false
}

func oracleAction(pattern, action string) bool {
	switch {
	case pattern == "*", pattern == action:
		return true
	case strings.HasSuffix(pattern, ":*"):
		return strings.HasPrefix(action, strings.TrimSuffix(pattern, "*"))
	}
	return false
}

func oracleResource(pattern, resource string) bool {
	switch {
	case pattern == "*", pattern == resource:
		return true
	case strings.HasSuffix(pattern, "/*"):
		return strings.HasPrefix(resource, strings.TrimSuffix(pattern, "*"))
	}
	return false
}

func oracleScope(scope, resource string) bool {
	return scope == "*" || resource == scope || strings.HasPrefix(resource, scope+"/")
}
