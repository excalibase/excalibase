package iam

import (
	"fmt"
	"strings"

	"github.com/excalibase/provisioning-poc/internal/authz"
)

// Both sets are derived from the code's catalogue, so there is no second list
// to keep in step.
var (
	knownActions     = catalogueSet()
	grantableService = grantableServices()
)

func catalogueSet() map[authz.Action]struct{} {
	set := make(map[authz.Action]struct{}, len(authz.All()))
	for _, action := range authz.All() {
		set[action] = struct{}{}
	}
	return set
}

func grantableServices() map[string]struct{} {
	set := map[string]struct{}{}
	for _, action := range authz.All() {
		if service := action.Service(); service != authz.ServicePlatform {
			set[service] = struct{}{}
		}
	}
	return set
}

func isPlatform(action string) bool { return strings.HasPrefix(action, authz.ServicePlatform+":") }

// actionMatcher is one statement's action patterns: "*", "service:*" or exact.
type actionMatcher struct {
	all      bool
	services map[string]struct{}
	exact    map[authz.Action]struct{}
}

func compileActions(patterns []string) (actionMatcher, error) {
	matcher := actionMatcher{services: map[string]struct{}{}, exact: map[authz.Action]struct{}{}}
	for _, pattern := range patterns {
		if isPlatform(pattern) {
			return actionMatcher{}, fmt.Errorf("action %s: platform actions cannot be granted", quote(pattern))
		}
		service, isService := strings.CutSuffix(pattern, ":*")
		switch _, grantable := grantableService[service]; {
		case pattern == "*":
			matcher.all = true
		case isService && grantable:
			matcher.services[service] = struct{}{}
		case isService:
			return actionMatcher{}, fmt.Errorf("action %s: unknown service", quote(pattern))
		default:
			if _, known := knownActions[authz.Action(pattern)]; !known {
				return actionMatcher{}, fmt.Errorf("action %s: not an action", quote(pattern))
			}
			matcher.exact[authz.Action(pattern)] = struct{}{}
		}
	}
	return matcher, nil
}

// matches never answers true for a platform action, whatever wildcard is asked.
func (m actionMatcher) matches(action authz.Action) bool {
	name := string(action)
	if isPlatform(name) {
		return false
	}
	if _, exact := m.exact[action]; exact || m.all {
		return true
	}
	service, _, _ := strings.Cut(name, ":")
	_, wild := m.services[service]
	return wild
}

// quote keeps a caller's text short and printable inside an error.
func quote(text string) string {
	const limit = 48
	if len(text) > limit {
		text = text[:limit] + "..."
	}
	return fmt.Sprintf("%q", text)
}
