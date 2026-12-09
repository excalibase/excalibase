package iam

import (
	"errors"
	"fmt"
)

// statement is one compiled statement. Nothing changes it after compile.
type statement struct {
	effect    Effect
	actions   actionMatcher
	resources []resourcePattern
}

// Policy is a compiled policy document. It is immutable, so one value is
// shared between goroutines and between requests.
type Policy struct {
	id          string
	version     int
	denyBearing bool
	statements  []statement
	document    Document
}

// Compile validates a document and compiles it as version `version` of the
// policy `id`. The document is copied, so the caller keeps no handle on it.
func Compile(id string, version int, doc Document) (*Policy, error) {
	if !validSegment(id) {
		return nil, fmt.Errorf("policy id %s is not a valid name", quote(id))
	}
	if version < 1 {
		return nil, errors.New("policy version must be 1 or more")
	}
	own := copyDocument(doc)
	compiled, err := compileStatements(own)
	if err != nil {
		return nil, err
	}
	policy := &Policy{id: id, version: version, statements: compiled, document: own}
	for _, one := range compiled {
		policy.denyBearing = policy.denyBearing || one.effect == Deny
	}
	return policy, nil
}

func compileStatements(doc Document) ([]statement, error) {
	if doc.Version != DocumentVersion {
		return nil, documentError(-1, "unknown version: only %d is understood", DocumentVersion)
	}
	if len(doc.Statements) == 0 || len(doc.Statements) > MaxStatements {
		return nil, documentError(-1, "statements must hold 1 to %d entries", MaxStatements)
	}
	if err := checkResourceCaps(doc); err != nil {
		return nil, err
	}
	compiled := make([]statement, len(doc.Statements))
	for i, source := range doc.Statements {
		one, err := compileStatement(source)
		if err != nil {
			return nil, documentError(i, "%v", err)
		}
		compiled[i] = one
	}
	return compiled, nil
}

func checkResourceCaps(doc Document) error {
	total := 0
	for i, one := range doc.Statements {
		if len(one.Resources) > MaxResourcesPerStatement {
			return documentError(i, "more than %d resources in one statement", MaxResourcesPerStatement)
		}
		total += len(one.Resources)
	}
	if total > MaxResourcesPerDocument {
		return documentError(-1, "more than %d resources in the document", MaxResourcesPerDocument)
	}
	return nil
}

func compileStatement(source Statement) (statement, error) {
	if source.Effect != Allow && source.Effect != Deny {
		return statement{}, fmt.Errorf("effect %s is neither allow nor deny", quote(string(source.Effect)))
	}
	if len(source.Actions) == 0 || len(source.Resources) == 0 {
		return statement{}, errors.New("actions and resources must not be empty")
	}
	actions, err := compileActions(source.Actions)
	if err != nil {
		return statement{}, err
	}
	resources := make([]resourcePattern, len(source.Resources))
	for i, text := range source.Resources {
		if resources[i], err = parsePattern(text); err != nil {
			return statement{}, fmt.Errorf("resource %s: %w", quote(text), err)
		}
	}
	return statement{effect: source.Effect, actions: actions, resources: resources}, nil
}

// ID is the policy's id.
func (p *Policy) ID() string { return p.id }

// Version is the version this form was compiled from.
func (p *Policy) Version() int { return p.version }

// DenyBearing is whether the policy has a deny statement, not whether that
// deny still restricts anything: one that matches nothing still counts. It is
// decided at creation and Revise refuses an edit that would change it.
func (p *Policy) DenyBearing() bool { return p.denyBearing }

// Document is a copy of the document this form was compiled from.
func (p *Policy) Document() Document { return copyDocument(p.document) }

// Revise compiles the next version of this policy. A policy that was created
// with a deny keeps one, and one created without never gets one, so a policy
// edit cannot move a member between the two ways of holding access.
func (p *Policy) Revise(version int, doc Document) (*Policy, error) {
	if version <= p.version {
		return nil, fmt.Errorf("version %d does not follow version %d", version, p.version)
	}
	next, err := Compile(p.id, version, doc)
	if err != nil {
		return nil, err
	}
	if next.denyBearing != p.denyBearing {
		return nil, errors.New("an edit cannot add the first deny to a policy or remove its last one")
	}
	return next, nil
}
