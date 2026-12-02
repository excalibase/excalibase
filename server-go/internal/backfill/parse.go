package backfill

import (
	"errors"
	"fmt"
	"slices"
	"strings"
)

// Statement is one UPDATE broken into the parts a batch is built from. Set
// and Where are the user's own text, cut from the original.
type Statement struct {
	Schema  string
	Table   string
	Set     string
	Where   string
	Targets []string
}

// refusedWords end an UPDATE's plain form when they appear outside brackets:
// each makes the rows a batch touches depend on more than its key range.
var refusedWords = []string{"from", "join", "using", "returning", "order", "limit", "group", "having",
	"union", "intersect", "except", "window", "offset", "fetch", "for", "with", "only"}

// ParseUpdate reads `UPDATE [schema.]table SET ... [WHERE ...]` and refuses
// everything else, so a batch can never touch more than its key range.
func ParseUpdate(sql string, d Dialect) (Statement, error) {
	tokens, err := scan(sql, d)
	if err != nil {
		return Statement{}, err
	}
	if n := len(tokens); n > 0 && tokens[n-1].isPunct(";") {
		tokens = tokens[:n-1]
	}
	if err := checkShape(tokens, d); err != nil {
		return Statement{}, err
	}
	statement, rest, err := readTable(tokens, d)
	if err != nil {
		return Statement{}, err
	}
	setAt, whereAt, err := regions(rest)
	if err != nil {
		return Statement{}, err
	}
	text := []rune(sql)
	statement.Set = strings.TrimSpace(string(text[rest[setAt+1].start:endOf(rest, whereAt)]))
	if whereAt < len(rest) {
		statement.Where = strings.TrimSpace(string(text[rest[whereAt].end:rest[len(rest)-1].end]))
	}
	if statement.Targets, err = readAssignments(rest[setAt+1 : whereAt]); err != nil {
		return Statement{}, err
	}
	if statement.Where == "" && whereAt < len(rest) {
		return Statement{}, errors.New("WHERE has no condition")
	}
	return statement, nil
}

func endOf(rest []token, whereAt int) int {
	if whereAt < len(rest) {
		return rest[whereAt-1].end
	}
	return rest[len(rest)-1].end
}

// checkShape refuses a stray ';', unbalanced brackets and a non-UPDATE.
func checkShape(tokens []token, d Dialect) error {
	if len(tokens) == 0 || !tokens[0].isWord("update") {
		return errors.New("only a single UPDATE statement can run as a backfill")
	}
	depth := 0
	for _, tok := range tokens {
		switch {
		case tok.isPunct(";"):
			return errors.New("a backfill is one statement; remove the extra ';'")
		case tok.isPunct("?") && d == MySQL, isNumberedPlaceholder(tok):
			return errors.New("placeholders ($1, ?) are not supported in a backfill: each batch binds its own key range")
		case tok.isPunct("("):
			depth++
		case tok.isPunct(")"):
			depth--
			if depth < 0 {
				return errors.New("a closing bracket has no opening one")
			}
		}
	}
	if depth != 0 {
		return errors.New("a bracket is never closed")
	}
	return nil
}

// nameOf is a table name as the database folds it: Postgres lower-cases an
// unquoted one, MySQL keeps the case it was written in.
func nameOf(tok token, d Dialect) string {
	if tok.kind == wordToken && d == MySQL {
		return tok.original
	}
	return tok.text
}

// readTable reads the table name after UPDATE and returns what follows it.
func readTable(tokens []token, d Dialect) (Statement, []token, error) {
	var parts []string
	at := 1
	for at < len(tokens) {
		if tokens[at].kind != wordToken && tokens[at].kind != nameToken {
			return Statement{}, nil, errors.New("UPDATE needs a table name")
		}
		parts = append(parts, nameOf(tokens[at], d))
		at++
		if at < len(tokens) && tokens[at].isPunct(".") {
			at++
			continue
		}
		break
	}
	if len(parts) == 0 || len(parts) > 2 {
		return Statement{}, nil, errors.New("UPDATE needs a table, or schema.table")
	}
	if at >= len(tokens) || !tokens[at].isWord("set") {
		return Statement{}, nil, errors.New("a table alias, ONLY or anything between the table and SET is not supported in a backfill")
	}
	statement := Statement{Table: parts[len(parts)-1]}
	if len(parts) == 2 {
		statement.Schema = parts[0]
	}
	return statement, tokens[at:], nil
}

// regions finds SET (index 0 of rest) and the top-level WHERE, refusing the
// words a batch cannot honour outside brackets.
func regions(rest []token) (setAt, whereAt int, err error) {
	whereAt = len(rest)
	depth := 0
	for at, tok := range rest {
		switch {
		case tok.isPunct("("):
			depth++
		case tok.isPunct(")"):
			depth--
		case depth > 0 || tok.kind != wordToken:
		case tok.isWord("where") && whereAt == len(rest):
			whereAt = at
		case slices.Contains(refusedWords, tok.text):
			return 0, 0, fmt.Errorf("%s is not supported in a backfill: each batch may only change rows of its own key range", strings.ToUpper(tok.text))
		}
	}
	if len(rest) < 2 || whereAt == 1 {
		return 0, 0, errors.New("SET has no assignments")
	}
	return 0, whereAt, nil
}

// readAssignments returns the column of each `col = value` and refuses a
// value that reads a column the statement writes: a batch replayed after a
// crash would then apply twice.
func readAssignments(region []token) ([]string, error) {
	var targets []string
	var values [][]token
	for _, assignment := range splitTopLevel(region) {
		target, value, err := splitAssignment(assignment)
		if err != nil {
			return nil, err
		}
		targets = append(targets, target)
		values = append(values, value)
	}
	for _, value := range values {
		for _, tok := range value {
			if (tok.kind == wordToken || tok.kind == nameToken) && slices.Contains(targets, strings.ToLower(tok.text)) {
				return nil, fmt.Errorf("SET reads %s, which it also writes, so a batch replayed after a crash would apply twice; write it so running it again gives the same result, for example SET %s = ... WHERE %s IS NULL", tok.text, tok.text, tok.text)
			}
		}
	}
	return targets, nil
}

func splitTopLevel(region []token) [][]token {
	var parts [][]token
	depth, from := 0, 0
	for at, tok := range region {
		switch {
		case tok.isPunct("("):
			depth++
		case tok.isPunct(")"):
			depth--
		case tok.isPunct(",") && depth == 0:
			parts, from = append(parts, region[from:at]), at+1
		}
	}
	return append(parts, region[from:])
}

func splitAssignment(assignment []token) (string, []token, error) {
	if len(assignment) < 3 {
		return "", nil, errors.New("each SET item must be column = value")
	}
	end := 0
	for end+1 < len(assignment) && (assignment[end].kind == wordToken || assignment[end].kind == nameToken) &&
		assignment[end+1].isPunct(".") {
		end += 2
	}
	if end+1 >= len(assignment) {
		return "", nil, errors.New("each SET item must be column = value")
	}
	target := assignment[end]
	if target.kind != wordToken && target.kind != nameToken || !assignment[end+1].isPunct("=") {
		return "", nil, errors.New("each SET item must be column = value; a (a, b) = (...) list is not supported")
	}
	return strings.ToLower(target.text), assignment[end+2:], nil
}

func isNumberedPlaceholder(tok token) bool {
	return tok.kind == wordToken && len(tok.text) > 1 && tok.text[0] == '$' && tok.text[1] >= '0' && tok.text[1] <= '9'
}
