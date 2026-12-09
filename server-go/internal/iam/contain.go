package iam

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/excalibase/provisioning-poc/internal/authz"
)

// BeyondError says which action on which resource a caller was asked to hand out and does not hold, or holds
// but is denied.
type BeyondError struct {
	Action   authz.Action
	Resource string
	// Denied is true when the caller holds the right but one of their own denies covers it.
	Denied bool
}

func (e *BeyondError) Error() string {
	if e.Denied {
		return fmt.Sprintf("%s on %s is denied to you, so you cannot give it", e.Action, e.Resource)
	}
	return fmt.Sprintf("you do not hold %s on %s, so you cannot give it", e.Action, e.Resource)
}

var errNoPolicy = errors.New("a grant names no policy")

// Contains reports whether the held grants cover everything the given grant allows, with none of it overlapping a
// deny among the held grants. It is deliberately strict: an allow must be covered by one statement of one held
// grant, never by two together, and any deny that might touch it refuses. A refusal where the answer is unclear is
// the safe side of a rule that stops someone handing out more than they hold.
func Contains(held []Grant, given Grant) error {
	if given.Policy == nil {
		return errNoPolicy
	}
	reach := newHeldReach(held)
	for _, one := range given.Policy.statements {
		if one.effect != Allow {
			continue
		}
		wanted := effectivePatterns(given.Scope, one.resources)
		for _, action := range grantableActions(one.actions) {
			if err := reach.containsAction(action, wanted); err != nil {
				return err
			}
		}
	}
	return nil
}

func grantableActions(matcher actionMatcher) []authz.Action {
	var matched []authz.Action
	for _, action := range authz.All() {
		if matcher.matches(action) {
			matched = append(matched, action)
		}
	}
	return matched
}

// reachOf is one statement of a held grant: the actions it names and the resources it reaches once the scope of
// its attachment limits it.
type reachOf struct {
	actions   actionMatcher
	resources []resourcePattern
}

// heldReach is what the held grants allow and deny, worked out once for a whole check.
type heldReach struct{ allows, denies []reachOf }

func newHeldReach(held []Grant) heldReach {
	var reach heldReach
	for _, grant := range held {
		if grant.Policy == nil {
			continue
		}
		for _, one := range grant.Policy.statements {
			entry := reachOf{actions: one.actions, resources: effectivePatterns(grant.Scope, one.resources)}
			if one.effect == Allow {
				reach.allows = append(reach.allows, entry)
			} else {
				reach.denies = append(reach.denies, entry)
			}
		}
	}
	return reach
}

func (r heldReach) containsAction(action authz.Action, wanted []resourcePattern) error {
	for _, want := range wanted {
		if !anyReach(r.allows, action, func(have resourcePattern) bool { return have.contains(want) }) {
			return &BeyondError{Action: action, Resource: want.String()}
		}
		if anyReach(r.denies, action, func(have resourcePattern) bool { return have.contains(want) || want.contains(have) }) {
			return &BeyondError{Action: action, Resource: want.String(), Denied: true}
		}
	}
	return nil
}

func anyReach(entries []reachOf, action authz.Action, test func(resourcePattern) bool) bool {
	for _, entry := range entries {
		if entry.actions.matches(action) && slices.ContainsFunc(entry.resources, test) {
			return true
		}
	}
	return false
}

// effectivePatterns are the resources a statement reaches once the scope of its attachment limits it.
func effectivePatterns(scope string, patterns []resourcePattern) []resourcePattern {
	if scope == ScopeAll {
		return patterns
	}
	var limited []resourcePattern
	for _, pattern := range patterns {
		limited = append(limited, pattern.within(scope)...)
	}
	return limited
}

// contains is whether every name the other pattern matches, this one matches too. Patterns form a tree, so two
// of them overlap exactly when one contains the other.
func (p resourcePattern) contains(other resourcePattern) bool {
	switch {
	case p.kind == patternAll:
		return true
	case other.kind == patternAll:
		return false
	case p.kind == patternExact:
		return other.kind == patternExact && p.text == other.text
	default:
		return strings.HasPrefix(other.text, p.text)
	}
}

// within is the part of this pattern that lies inside a project scope: the project itself and what it holds.
func (p resourcePattern) within(scope string) []resourcePattern {
	whole := []resourcePattern{{kind: patternExact, text: scope}, {kind: patternDescendants, text: scope + "/"}}
	switch {
	case p.kind == patternAll:
		return whole
	case p.kind == patternExact:
		return keepIf(p, p.text == scope || strings.HasPrefix(p.text, scope+"/"))
	case strings.HasPrefix(p.text, scope+"/"):
		return []resourcePattern{p}
	case strings.HasPrefix(scope+"/", p.text):
		return whole
	}
	return nil
}

func keepIf(p resourcePattern, keep bool) []resourcePattern {
	if keep {
		return []resourcePattern{p}
	}
	return nil
}

// String is the pattern as a document writes it.
func (p resourcePattern) String() string {
	switch p.kind {
	case patternAll:
		return "*"
	case patternDescendants:
		return p.text + "*"
	}
	return p.text
}

// NamesAction reports whether any of the action patterns matches the action.
func NamesAction(patterns []string, action authz.Action) bool {
	matcher, err := compileActions(patterns)
	return err == nil && matcher.matches(action)
}
