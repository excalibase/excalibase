package docperm

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
)

// The expression tree the engine's BoolExpParser builds from a filter or check.
// Only its shape matters here: the engine enforces a flat comparison group and
// nothing else.
type expression interface{}

type (
	// matchAll is the empty object.
	matchAll struct{}
	// comparison is one operator on one column.
	comparison struct {
		column, operator string
		operand          operand
	}
	andGroup     struct{ items []expression }
	orGroup      struct{ items []expression }
	notGroup     struct{}
	relationship struct{}
	existsGroup  struct{}
	sessionCheck struct{}
)

// operand is a literal (string, bool, number, a list of those) or a session variable.
type operand struct {
	session bool
	value   any
}

const (
	opIsNull = "_is_null"
	opIn     = "_in"
	opNin    = "_nin"
	opLike   = "_like"
	opNlike  = "_nlike"
	opEq     = "_eq"
	opNeq    = "_neq"
	opGt     = "_gt"
	opGte    = "_gte"
	opLt     = "_lt"
	opLte    = "_lte"

	sessionPrefix = "x-excalibase-"
)

var comparisonOperators = map[string]bool{opEq: true, opNeq: true, opGt: true, opGte: true, opLt: true, opLte: true,
	opIn: true, opNin: true, opLike: true, opNlike: true, opIsNull: true}

var errNotAnObject = errors.New("an expression must be an object")

func looksLikeSessionVariable(text string) bool {
	return len(text) >= len(sessionPrefix) && strings.EqualFold(text[:len(sessionPrefix)], sessionPrefix)
}

// parseExpression mirrors BoolExpParser: an empty object matches everything,
// one term is itself, several terms are an and.
func parseExpression(raw json.RawMessage) (expression, error) {
	fields, err := decodeObject(raw)
	if err != nil {
		return nil, errNotAnObject
	}
	if len(fields) == 0 {
		return matchAll{}, nil
	}
	terms := make([]expression, 0, len(fields))
	for _, key := range sortedKeys(fields) {
		term, err := parseTerm(key, fields[key])
		if err != nil {
			return nil, err
		}
		terms = append(terms, term)
	}
	if len(terms) == 1 {
		return terms[0], nil
	}
	return andGroup{items: terms}, nil
}

func parseTerm(key string, value json.RawMessage) (expression, error) {
	switch key {
	case "_and", "_or":
		return parseGroup(key, value)
	case "_not":
		return notGroup{}, nil
	case "_exists":
		return existsGroup{}, nil
	}
	if looksLikeSessionVariable(key) {
		return sessionCheck{}, nil
	}
	operators, err := decodeObject(value)
	if err != nil {
		return nil, fmt.Errorf("%q must map to an object", key)
	}
	if len(operators) == 0 || !allComparisons(operators) {
		return relationship{}, nil
	}
	compares := make([]expression, 0, len(operators))
	for _, name := range sortedKeys(operators) {
		parsed, err := parseOperand(name, operators[name])
		if err != nil {
			return nil, fmt.Errorf("%q %s: %w", key, name, err)
		}
		compares = append(compares, comparison{column: key, operator: name, operand: parsed})
	}
	if len(compares) == 1 {
		return compares[0], nil
	}
	return andGroup{items: compares}, nil
}

func parseGroup(key string, value json.RawMessage) (expression, error) {
	var raws []json.RawMessage
	if err := json.Unmarshal(value, &raws); err != nil || raws == nil {
		return nil, fmt.Errorf("%s takes an array", key)
	}
	items := make([]expression, 0, len(raws))
	for _, raw := range raws {
		item, err := parseExpression(raw)
		if err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	if key == "_and" {
		return andGroup{items: items}, nil
	}
	return orGroup{items: items}, nil
}

func allComparisons(operators map[string]json.RawMessage) bool {
	for name := range operators {
		if !comparisonOperators[name] {
			return false
		}
	}
	return true
}

func parseOperand(operator string, raw json.RawMessage) (operand, error) {
	switch operator {
	case opIsNull:
		var flag bool
		if json.Unmarshal(raw, &flag) != nil {
			return operand{}, errors.New("takes true or false")
		}
		return operand{value: flag}, nil
	case opIn, opNin:
		return parseListOperand(raw)
	}
	value, err := decodeValue(raw)
	if err != nil {
		return operand{}, err
	}
	if text, isText := value.(string); isText {
		return textOperand(text), nil
	}
	return operand{value: value}, nil
}

func parseListOperand(raw json.RawMessage) (operand, error) {
	value, err := decodeValue(raw)
	if err != nil {
		return operand{}, err
	}
	switch typed := value.(type) {
	case string:
		return textOperand(typed), nil
	case []any:
		return operand{value: typed}, nil
	}
	return operand{}, errors.New("takes an array or a session variable holding one")
}

func textOperand(text string) operand {
	return operand{session: looksLikeSessionVariable(text), value: text}
}

// decodeValue reads a JSON value as plain Go: numbers keep their text.
func decodeValue(raw json.RawMessage) (any, error) {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		return nil, err
	}
	return numbered(value)
}

func numbered(value any) (any, error) {
	switch typed := value.(type) {
	case json.Number:
		return parseNumber(string(typed))
	case []any:
		for index, item := range typed {
			converted, err := numbered(item)
			if err != nil {
				return nil, err
			}
			typed[index] = converted
		}
	}
	return value, nil
}

func decodeObject(raw json.RawMessage) (map[string]json.RawMessage, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil || fields == nil {
		return nil, errNotAnObject
	}
	return fields, nil
}

func sortedKeys(fields map[string]json.RawMessage) []string {
	keys := make([]string, 0, len(fields))
	for key := range fields {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}
