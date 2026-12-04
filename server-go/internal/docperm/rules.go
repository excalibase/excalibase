package docperm

import (
	"errors"
	"fmt"
	"strings"
)

const keyProblem = "%s: %w"

// expressionFor checks the filter or check named key, which the engine's parser
// needs to be there: nothing is defaulted to every row.
func (p permissionChecker) expressionFor(key string) error {
	raw, present := p.fields[key]
	if !present {
		return fmt.Errorf("a %s is required: an expression, {} for every document", key)
	}
	parsed, err := parseExpression(raw)
	if err != nil {
		return fmt.Errorf(keyProblem, key, err)
	}
	compares, err := flatCompares(parsed)
	if err != nil {
		return fmt.Errorf(keyProblem, key, err)
	}
	for _, compare := range compares {
		if err := p.rule(compare); err != nil {
			return fmt.Errorf(keyProblem, key, err)
		}
	}
	return nil
}

// flatCompares is PermissionTranslator.shape: a comparison, or one flat _and or
// _or of comparisons. Anything else cannot be enforced exactly.
func flatCompares(parsed expression) ([]comparison, error) {
	switch typed := parsed.(type) {
	case matchAll:
		return nil, nil
	case comparison:
		return []comparison{typed}, nil
	case andGroup:
		return flat(typed.items)
	case orGroup:
		return flat(typed.items)
	case notGroup:
		return nil, errors.New("_not cannot be enforced on MongoDB yet")
	case relationship:
		return nil, errors.New("a relationship filter cannot be enforced on MongoDB yet")
	case existsGroup:
		return nil, errors.New("_exists cannot be enforced on MongoDB yet")
	case sessionCheck:
		return nil, errors.New("a session variable check cannot be enforced on MongoDB yet")
	}
	return nil, errNotAnObject
}

func flat(items []expression) ([]comparison, error) {
	compares := make([]comparison, 0, len(items))
	for _, item := range items {
		compare, ok := item.(comparison)
		if !ok {
			return nil, errors.New("a nested _and/_or/_not group cannot be enforced on MongoDB yet: " +
				"use one flat _and or _or of column comparisons")
		}
		compares = append(compares, compare)
	}
	return compares, nil
}

// rule is PermissionTranslator.rule followed by RowSecurity.validate.
func (p permissionChecker) rule(compare comparison) error {
	field := compare.column
	if field == mongoIDKey {
		field = idField
	}
	if !p.def.declares(field) {
		return fmt.Errorf(undeclaredColumn, compare.column, p.def.name)
	}
	kind := p.def.kindOf(field)
	if compare.operator == opIsNull {
		if !isFlag(compare.operand.value) {
			return fmt.Errorf("_is_null on %q takes true or false", field)
		}
		return nil
	}
	text, err := ruleValue(kind, field, compare)
	if err != nil {
		return err
	}
	return p.validateRule(kind, field, compare.operator, text)
}

func ruleValue(kind, field string, compare comparison) (string, error) {
	list := compare.operator == opIn || compare.operator == opNin
	if compare.operand.session {
		if list {
			return "", errors.New("_in/_nin with a session variable cannot be enforced on MongoDB yet")
		}
		return claimOpen + "x" + claimClose, nil
	}
	if list {
		return listText(kind, field, compare.operand.value)
	}
	text, err := scalarText(kind, compare.operand.value)
	if err != nil {
		return "", fmt.Errorf(fieldProblem, field, err)
	}
	return text, nil
}

func listText(kind, field string, literal any) (string, error) {
	items, ok := literal.([]any)
	if !ok || len(items) == 0 {
		return "", fmt.Errorf("_in/_nin on %q takes a non-empty list", field)
	}
	texts := make([]string, 0, len(items))
	for _, item := range items {
		text, err := scalarText(kind, item)
		if err != nil {
			return "", fmt.Errorf(fieldProblem, field, err)
		}
		if strings.HasPrefix(text, claimOpen) || strings.HasSuffix(text, claimClose) {
			return "", fmt.Errorf("a list value on %q starts or ends like a claim ({{...}}), which the joined list could turn into one", field)
		}
		if strings.Contains(text, ",") {
			return "", fmt.Errorf("a list value on %q holds a comma, which the rule model would split", field)
		}
		if paddedOrEmpty(text) {
			return "", fmt.Errorf("a list value on %q is empty or has a leading or trailing space", field)
		}
		texts = append(texts, text)
	}
	return strings.Join(texts, ","), nil
}

// validateRule is RowSecurity.validate for one rule.
func (p permissionChecker) validateRule(kind, field, operator, text string) error {
	switch operator {
	case opLike, opNlike:
		if kind != kindString {
			return fmt.Errorf("%s needs a string field, but %q is %s", operator, field, kind)
		}
		if !isClaim(text) && !likeUsable(text) {
			return fmt.Errorf("%s pattern on %q ends in an escape or is over the size limits", operator, field)
		}
		return nil
	case opGt, opGte, opLt, opLte:
		if kind == kindBoolean || kind == kindObjectID {
			return fmt.Errorf("%s is not supported on %s field %q", operator, kind, field)
		}
	}
	if isClaim(text) {
		return nil
	}
	for _, item := range literalItems(operator, text) {
		if !validForKind(kind, item) {
			return fmt.Errorf("the value of the rule on %q is not a valid %s", field, kind)
		}
	}
	return nil
}

// literalItems is how the rule model reads a value: a list is split at commas.
func literalItems(operator, text string) []string {
	if operator != opIn && operator != opNin {
		return []string{text}
	}
	items := strings.Split(text, ",")
	for index := range items {
		items[index] = strings.TrimSpace(items[index])
	}
	return items
}

func isFlag(value any) bool {
	_, ok := value.(bool)
	return ok
}
