package advisors

import (
	"bytes"
	"encoding/json"
	"slices"
	"strings"
)

// reach is what a boolean expression matches, whatever the data. The order matters: an AND is the least of its
// parts and an OR the greatest.
type reach int

const (
	reachNone reach = iota
	// reachSome depends on the row or the caller.
	reachSome
	// reachValued is every row in which the compared column is not NULL: a pattern of only %.
	reachValued
	reachAll
)

const sessionPrefix = "x-excalibase-"

// The session variables the engine sets itself (Principal.sessionVariables).
const (
	sessionRole      = sessionPrefix + "role"
	sessionProjectID = sessionPrefix + "project-id"
	sessionUserID    = sessionPrefix + "user-id"
)

// everyRowFor is what the role's expression matches: absent, {}, an empty _and, _nin [], a pattern of only %, a
// session check that is always true for the role, or what comes out so through _and, _or and _not.
func everyRowFor(role string, expression json.RawMessage) reach {
	trimmed := bytes.TrimSpace(expression)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return reachAll
	}
	return ruleReach{role: role}.of(trimmed)
}

type ruleReach struct{ role string }

// all of the parts hold: an AND. No part at all is every row.
func allOf(parts []reach) reach {
	result := reachAll
	for _, part := range parts {
		result = min(result, part)
	}
	return result
}

// one of the parts holds: an OR. No part at all is no row.
func anyOf(parts []reach) reach {
	result := reachNone
	for _, part := range parts {
		result = max(result, part)
	}
	return result
}

func (r ruleReach) of(expression json.RawMessage) reach {
	var object map[string]json.RawMessage
	if json.Unmarshal(expression, &object) != nil || object == nil {
		return reachSome
	}
	parts := make([]reach, 0, len(object))
	for key, value := range object {
		parts = append(parts, r.term(key, value))
	}
	return allOf(parts)
}

func (r ruleReach) term(key string, value json.RawMessage) reach {
	switch key {
	case "_and", "_or":
		var terms []json.RawMessage
		if json.Unmarshal(value, &terms) != nil {
			return reachSome
		}
		parts := make([]reach, len(terms))
		for i, term := range terms {
			parts[i] = r.of(term)
		}
		if key == "_and" {
			return allOf(parts)
		}
		return anyOf(parts)
	case "_not":
		switch r.of(value) {
		case reachAll:
			return reachNone
		case reachNone:
			return reachAll
		}
		return reachSome
	case "_exists":
		return reachSome
	}
	if name := strings.ToLower(key); strings.HasPrefix(name, sessionPrefix) {
		return r.session(name, value)
	}
	return comparisonsReach(value)
}

// comparisonsReach reads a column's or session variable's comparisons. A relationship, which has none, depends
// on the related rows.
func comparisonsReach(value json.RawMessage) reach {
	var comparisons map[string]json.RawMessage
	if json.Unmarshal(value, &comparisons) != nil || len(comparisons) == 0 {
		return reachSome
	}
	parts := make([]reach, 0, len(comparisons))
	for operator, operand := range comparisons {
		parts = append(parts, operatorReach(operator, operand))
	}
	return allOf(parts)
}

func operatorReach(operator string, operand json.RawMessage) reach {
	var list []json.RawMessage
	empty := json.Unmarshal(operand, &list) == nil && list != nil && len(list) == 0
	var pattern string
	anything := json.Unmarshal(operand, &pattern) == nil && pattern != "" && strings.Trim(pattern, "%") == ""
	switch {
	case operator == "_nin" && empty:
		return reachAll
	case operator == "_like" && anything:
		return reachValued
	case operator == "_in" && empty, operator == "_nlike" && anything:
		return reachNone
	}
	return reachSome
}

// session reads a check on a session variable. One the engine always sets for this role answers the same for every
// row; the role's value is known too.
func (r ruleReach) session(name string, value json.RawMessage) reach {
	var comparisons map[string]json.RawMessage
	if json.Unmarshal(value, &comparisons) != nil || len(comparisons) == 0 {
		return reachSome
	}
	parts := make([]reach, 0, len(comparisons))
	for operator, operand := range comparisons {
		parts = append(parts, r.sessionOperator(name, operator, operand))
	}
	return allOf(parts)
}

func (r ruleReach) sessionOperator(name, operator string, operand json.RawMessage) reach {
	always := name == sessionRole || name == sessionProjectID || (name == sessionUserID && r.role != anonRole)
	never := name == sessionUserID && r.role == anonRole
	var absent bool
	switch {
	case operator == "_is_null" && json.Unmarshal(operand, &absent) == nil && (always || never):
		return certain(absent == never)
	case name == sessionRole:
		return r.roleCheck(operator, operand)
	}
	return operatorReach(operator, operand)
}

func (r ruleReach) roleCheck(operator string, operand json.RawMessage) reach {
	var one string
	var list []string
	switch {
	case (operator == "_eq" || operator == "_neq") && json.Unmarshal(operand, &one) == nil:
		return certain((one == r.role) == (operator == "_eq"))
	case (operator == "_in" || operator == "_nin") && json.Unmarshal(operand, &list) == nil:
		return certain(slices.Contains(list, r.role) == (operator == "_in"))
	}
	return reachSome
}

func certain(holds bool) reach {
	if holds {
		return reachAll
	}
	return reachNone
}
