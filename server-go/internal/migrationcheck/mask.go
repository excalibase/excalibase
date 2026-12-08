package migrationcheck

import (
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

type span struct{ start, end int }

var dollarTag = regexp.MustCompile(`^\$[A-Za-z_]*\$`)

// mask blanks string literals, comments and dollar-quoted bodies with spaces
// of the same length, so offsets in the masked text are offsets in the
// script. Quoted names stay: statements read them.
func mask(engine Engine, script string) string {
	out := []byte(script)
	for index := 0; index < len(script); index++ {
		end := maskedEnd(engine, script, index)
		if end <= index {
			continue
		}
		if !keepsText(engine, script, index) {
			blank(out, index, end)
		}
		index = end - 1
	}
	return string(out)
}

// maskComments blanks only comments, so the end of a statement's code is
// found even when it ends in a string.
func maskComments(engine Engine, script string) string {
	out := []byte(script)
	for index := 0; index < len(script); index++ {
		end := maskedEnd(engine, script, index)
		if end <= index {
			continue
		}
		if isCommentStart(engine, script, index) {
			blank(out, index, end)
		}
		index = end - 1
	}
	return string(out)
}

func isCommentStart(engine Engine, script string, index int) bool {
	return strings.HasPrefix(script[index:], "--") || strings.HasPrefix(script[index:], "/*") ||
		(engine == MySQL && script[index] == '#')
}

// maskedEnd is where the quoted text or comment opening at index ends, or
// index when none opens there.
func maskedEnd(engine Engine, script string, index int) int {
	switch {
	case script[index] == '\'' || script[index] == '"' || script[index] == '`':
		return closeQuote(script, index, backslashEscapes(engine, script, index)) + 1
	case strings.HasPrefix(script[index:], "--") || (engine == MySQL && script[index] == '#'):
		return lineEnd(script, index)
	case strings.HasPrefix(script[index:], "/*"):
		return blockCommentEnd(script, index)
	case engine == Postgres && script[index] == '$' && !afterNameChar(script, index):
		return dollarBodyEnd(script, index)
	}
	return index
}

// keepsText says the quoted text at index is a name, which statements read.
func keepsText(engine Engine, script string, index int) bool {
	return script[index] == '`' || (script[index] == '"' && engine == Postgres)
}

func blank(out []byte, from, to int) {
	for index := from; index < to && index < len(out); index++ {
		if out[index] != '\n' {
			out[index] = ' '
		}
	}
}

func blockCommentEnd(script string, index int) int {
	if end := strings.Index(script[index+2:], "*/"); end >= 0 {
		return index + 2 + end + 2
	}
	return len(script)
}

func dollarBodyEnd(script string, index int) int {
	tag := dollarTag.FindString(script[index:])
	if tag == "" {
		return index
	}
	if end := strings.Index(script[index+len(tag):], tag); end >= 0 {
		return index + len(tag) + end + len(tag)
	}
	return len(script)
}

// afterNameChar says the byte before index belongs to a word, so a $ there
// is part of a name and opens no dollar quote.
func afterNameChar(script string, index int) bool {
	return index > 0 && isNameByte(script[index-1])
}

// isNameByte counts any non-ASCII byte as a name's: Postgres names may hold letters past ASCII.
func isNameByte(b byte) bool {
	return b == '_' || b == '$' || b >= utf8.RuneSelf || unicode.IsLetter(rune(b)) || unicode.IsDigit(rune(b))
}

// backslashEscapes says a backslash escapes the next byte inside the quote
// at open: every MySQL string, and a Postgres E'...' string.
func backslashEscapes(engine Engine, script string, open int) bool {
	if engine == MySQL {
		return script[open] != '`'
	}
	return script[open] == '\'' && open > 0 && (script[open-1] == 'E' || script[open-1] == 'e') &&
		!afterNameChar(script, open-1)
}

// closeQuote is the index of the quote closing the one at open; a doubled
// quote stays inside, and so does a backslash escape where one applies.
func closeQuote(script string, open int, escapes bool) int {
	quote := script[open]
	for index := open + 1; index < len(script); index++ {
		switch {
		case script[index] == '\\' && escapes:
			index++
		case script[index] == quote && index+1 < len(script) && script[index+1] == quote:
			index++
		case script[index] == quote:
			return index
		}
	}
	return len(script) - 1
}

func lineEnd(script string, from int) int {
	if end := strings.IndexByte(script[from:], '\n'); end >= 0 {
		return from + end
	}
	return len(script)
}

// splitStatements cuts the masked script at its semicolons, keeping the
// statements that hold more than space.
func splitStatements(masked string) []span {
	var spans []span
	start, depth := 0, 0
	for index := 0; index <= len(masked); index++ {
		if index < len(masked) {
			switch masked[index] {
			case '(':
				depth++
			case ')':
				depth = max(depth-1, 0)
			}
		}
		// A semicolon inside parentheses belongs to the statement, as in CREATE RULE ... DO (a; b).
		if index < len(masked) && (masked[index] != ';' || depth > 0) {
			continue
		}
		if strings.TrimSpace(masked[start:index]) != "" {
			spans = append(spans, span{start, index})
		}
		start = index + 1
	}
	return spans
}

// hasTopLevelComma says a statement does several things at once.
func hasTopLevelComma(masked string) bool {
	depth := 0
	for index := 0; index < len(masked); index++ {
		switch masked[index] {
		case '(':
			depth++
		case ')':
			depth--
		case ',':
			if depth == 0 {
				return true
			}
		}
	}
	return false
}
