package iam

import (
	"strings"

	"github.com/excalibase/provisioning-poc/internal/authz"
)

// ScopeAll is an attachment that covers the whole org.
const ScopeAll = "*"

const projectScopePrefix = "project/"

// ProjectScope is the scope of an attachment limited to one project and
// everything in it, the project's own resource included.
func ProjectScope(projectID string) string { return projectScopePrefix + projectID }

// Grant is one attachment: a policy and the scope it applies in. A scope
// limits what a policy's allow and its deny reach alike.
type Grant struct {
	Policy *Policy
	Scope  string
}

// Outcome is why a decision came out as it did.
type Outcome string

const (
	OutcomeAllow        Outcome = "allow"
	OutcomeExplicitDeny Outcome = "explicit-deny"
	OutcomeNoAllow      Outcome = "no-allow"
	// OutcomeInvalidInput is a request or grant that is nil, unknown or malformed.
	OutcomeInvalidInput Outcome = "invalid-input"
)

// Decision is the answer and what decided it, for the audit log. It names a
// policy and a statement by position and carries nothing from the request.
type Decision struct {
	Allowed bool
	Outcome Outcome
	// PolicyID, PolicyVersion and Statement (0-based) name the deciding
	// statement; Statement is -1 when none decided.
	PolicyID      string
	PolicyVersion int
	Statement     int
}

var (
	denyInvalid = Decision{Outcome: OutcomeInvalidInput, Statement: -1}
	denyNoAllow = Decision{Outcome: OutcomeNoAllow, Statement: -1}
)

// Decide answers whether the grants allow the action on the resource. Deny
// wins over everything in any grant; otherwise an allow is needed; otherwise
// the answer is deny. It reads all of the grants so that the statement it
// names does not depend on their order.
func Decide(grants []Grant, action authz.Action, resource string) Decision {
	if _, known := knownActions[action]; !known || !ValidResource(resource) {
		return denyInvalid
	}
	denying, allowing, valid := scan(grants, action, resource)
	switch {
	case !valid:
		return denyInvalid
	case denying.Statement >= 0:
		denying.Outcome = OutcomeExplicitDeny
		return denying
	case allowing.Statement >= 0:
		allowing.Allowed, allowing.Outcome = true, OutcomeAllow
		return allowing
	}
	return denyNoAllow
}

// scan finds the lowest matching deny and allow among the grants in scope, and
// reports false at the first grant that is not usable.
func scan(grants []Grant, action authz.Action, resource string) (denying, allowing Decision, valid bool) {
	denying.Statement, allowing.Statement = -1, -1
	for _, grant := range grants {
		inScope, usable := grant.covers(resource)
		if !usable {
			return denying, allowing, false
		}
		if !inScope {
			continue
		}
		for index, one := range grant.Policy.statements {
			if !one.matches(action, resource) {
				continue
			}
			found := Decision{PolicyID: grant.Policy.id, PolicyVersion: grant.Policy.version, Statement: index}
			if one.effect == Deny {
				denying = earlier(denying, found)
			} else {
				allowing = earlier(allowing, found)
			}
		}
	}
	return denying, allowing, true
}

// earlier picks the lower of two decisions by (policy, version, statement),
// and treats an unset one as higher than any.
func earlier(have, found Decision) Decision {
	if have.Statement < 0 {
		return found
	}
	switch {
	case found.PolicyID != have.PolicyID:
		if found.PolicyID < have.PolicyID {
			return found
		}
	case found.PolicyVersion != have.PolicyVersion:
		if found.PolicyVersion < have.PolicyVersion {
			return found
		}
	case found.Statement < have.Statement:
		return found
	}
	return have
}

// covers reports whether the resource is in the grant's scope, and whether the
// grant is usable at all: a nil or zero policy or a scope that is not "*" or
// one project makes the grant invalid, and an invalid grant denies the lot.
func (g Grant) covers(resource string) (inScope, valid bool) {
	if g.Policy == nil || g.Policy.id == "" || g.Policy.version < 1 {
		return false, false
	}
	if g.Scope == ScopeAll {
		return true, true
	}
	project, isProject := strings.CutPrefix(g.Scope, projectScopePrefix)
	if !isProject || !validSegment(project) {
		return false, false
	}
	return resource == g.Scope || strings.HasPrefix(resource, g.Scope+"/"), true
}

func (s statement) matches(action authz.Action, resource string) bool {
	if !s.actions.matches(action) {
		return false
	}
	for _, pattern := range s.resources {
		if pattern.matches(resource) {
			return true
		}
	}
	return false
}
