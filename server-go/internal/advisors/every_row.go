package advisors

import (
	"bytes"
	"encoding/json"
	"strings"
)

// reach is what a boolean expression matches, whatever the data: every row, no row, or it depends on the row.
type reach int

const (
	reachSome reach = iota
	reachAll
	reachNone
)

// matchesEveryRow reports a boolean expression that is true for every row, as the engine reads it: absent, {},
// an empty _and, _nin [], a pattern of only %, or what comes out so through _and, _or and _not.
func matchesEveryRow(expression json.RawMessage) bool {
	trimmed := bytes.TrimSpace(expression)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return true
	}
	return reachOf(trimmed) == reachAll
}

// all of the parts hold: an AND. No part at all is every row.
func allOf(parts []reach) reach {
	result := reachAll
	for _, part := range parts {
		if part == reachNone {
			return reachNone
		}
		if part == reachSome {
			result = reachSome
		}
	}
	return result
}

// one of the parts holds: an OR. No part at all is no row.
func anyOf(parts []reach) reach {
	result := reachNone
	for _, part := range parts {
		if part == reachAll {
			return reachAll
		}
		if part == reachSome {
			result = reachSome
		}
	}
	return result
}

func reachOf(expression json.RawMessage) reach {
	var object map[string]json.RawMessage
	if json.Unmarshal(expression, &object) != nil || object == nil {
		return reachSome
	}
	parts := make([]reach, 0, len(object))
	for key, value := range object {
		parts = append(parts, termReach(key, value))
	}
	return allOf(parts)
}

func termReach(key string, value json.RawMessage) reach {
	switch key {
	case "_and", "_or":
		var terms []json.RawMessage
		if json.Unmarshal(value, &terms) != nil {
			return reachSome
		}
		parts := make([]reach, len(terms))
		for i, term := range terms {
			parts[i] = reachOf(term)
		}
		if key == "_and" {
			return allOf(parts)
		}
		return anyOf(parts)
	case "_not":
		switch reachOf(value) {
		case reachAll:
			return reachNone
		case reachNone:
			return reachAll
		}
		return reachSome
	case "_exists":
		return reachSome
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
	case operator == "_nin" && empty, operator == "_like" && anything:
		return reachAll
	case operator == "_in" && empty, operator == "_nlike" && anything:
		return reachNone
	}
	return reachSome
}
