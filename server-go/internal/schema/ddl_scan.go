package schema

import "strings"

var transactionControlWords = map[string]bool{
	"begin": true, "start": true, "commit": true, "end": true,
	"rollback": true, "abort": true, "savepoint": true, "release": true,
}

// HasTransactionControl is a script with a statement of its own that begins, ends or splits a transaction
// (BEGIN, START TRANSACTION, COMMIT, END, ROLLBACK, ABORT, SAVEPOINT, RELEASE). The script is read once, left to
// right, the way Postgres lexes it: comments, strings, quoted identifiers and dollar-quoted bodies are set aside, so
// a CASE ... END, a function body or a ";" inside a quote does not count, and the END of a BEGIN ATOMIC body (PG14+)
// is not a statement of its own.
func HasTransactionControl(script string) bool {
	sc := sqlScanner{src: script}
	atStart, atomicDepth, previous := true, 0, ""
	for sc.pos < len(sc.src) {
		switch {
		case sc.skipSpaceAndComments():
		case sc.src[sc.pos] == ';':
			sc.pos++
			atStart, previous = true, ""
		case isWordStart(sc.src[sc.pos]):
			word := sc.readWord()
			if strings.EqualFold(word, "e") && sc.peek() == '\'' {
				sc.skipSingleQuoted(true)
				atStart, previous = false, ""
				continue
			}
			word = strings.ToLower(word)
			if atStart && atomicDepth > 0 && word == "end" {
				atomicDepth--
			} else if atStart && transactionControlWords[word] {
				return true
			} else if !atStart && word == "atomic" && previous == "begin" {
				atomicDepth++
			}
			atStart, previous = false, word
		default:
			sc.skipQuotedOrByte()
			atStart, previous = false, ""
		}
	}
	return false
}

type sqlScanner struct {
	src string
	pos int
}

func (sc *sqlScanner) peek() byte {
	if sc.pos < len(sc.src) {
		return sc.src[sc.pos]
	}
	return 0
}

func isWordStart(c byte) bool {
	return c == '_' || c >= 0x80 || (c|0x20 >= 'a' && c|0x20 <= 'z') || (c >= '0' && c <= '9')
}

func isWordChar(c byte) bool { return isWordStart(c) || c == '$' }

func (sc *sqlScanner) readWord() string {
	start := sc.pos
	for sc.pos < len(sc.src) && isWordChar(sc.src[sc.pos]) {
		sc.pos++
	}
	return sc.src[start:sc.pos]
}

// skipSpaceAndComments moves past whitespace, a -- comment or a /* */ comment (which nests) and says whether it moved.
func (sc *sqlScanner) skipSpaceAndComments() bool {
	start := sc.pos
	switch c := sc.src[sc.pos]; {
	case c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '\f' || c == '\v':
		sc.pos++
	case strings.HasPrefix(sc.src[sc.pos:], "--"):
		end := strings.IndexByte(sc.src[sc.pos:], '\n')
		sc.pos = endOr(sc.pos, end, len(sc.src))
	case strings.HasPrefix(sc.src[sc.pos:], "/*"):
		sc.skipBlockComment()
	}
	return sc.pos > start
}

func endOr(from, found, limit int) int {
	if found < 0 {
		return limit
	}
	return from + found
}

func (sc *sqlScanner) skipBlockComment() {
	depth := 0
	for sc.pos < len(sc.src) {
		switch {
		case strings.HasPrefix(sc.src[sc.pos:], "/*"):
			depth++
			sc.pos += 2
		case strings.HasPrefix(sc.src[sc.pos:], "*/"):
			depth--
			sc.pos += 2
			if depth == 0 {
				return
			}
		default:
			sc.pos++
		}
	}
}

// skipQuotedOrByte moves past a string, a quoted identifier or a dollar-quoted body, or else one byte.
func (sc *sqlScanner) skipQuotedOrByte() {
	switch sc.src[sc.pos] {
	case '\'':
		sc.skipSingleQuoted(false)
	case '"':
		sc.skipDoubleQuoted()
	case '$':
		if !sc.skipDollarQuoted() {
			sc.pos++
		}
	default:
		sc.pos++
	}
}

// skipSingleQuoted moves past a '...' string with ” as a quote; an E string also takes backslash escapes.
func (sc *sqlScanner) skipSingleQuoted(escapes bool) {
	sc.pos++
	for sc.pos < len(sc.src) {
		switch {
		case escapes && sc.src[sc.pos] == '\\':
			sc.pos += 2
		case sc.src[sc.pos] != '\'':
			sc.pos++
		case sc.pos+1 < len(sc.src) && sc.src[sc.pos+1] == '\'':
			sc.pos += 2
		default:
			sc.pos++
			return
		}
	}
	sc.pos = len(sc.src)
}

func (sc *sqlScanner) skipDoubleQuoted() {
	sc.pos++
	for sc.pos < len(sc.src) {
		switch {
		case sc.src[sc.pos] != '"':
			sc.pos++
		case sc.pos+1 < len(sc.src) && sc.src[sc.pos+1] == '"':
			sc.pos += 2
		default:
			sc.pos++
			return
		}
	}
}

// skipDollarQuoted moves past a $tag$ ... $tag$ body, to the end of the script when it never closes, and says
// whether there was one: a $ inside a word is read with the word, and one that opens a parameter like $1 is not a quote.
func (sc *sqlScanner) skipDollarQuoted() bool {
	tagEnd := sc.pos + 1
	if tagEnd < len(sc.src) && isWordStart(sc.src[tagEnd]) && !(sc.src[tagEnd] >= '0' && sc.src[tagEnd] <= '9') {
		for tagEnd < len(sc.src) && isWordChar(sc.src[tagEnd]) && sc.src[tagEnd] != '$' {
			tagEnd++
		}
	}
	if tagEnd >= len(sc.src) || sc.src[tagEnd] != '$' {
		return false
	}
	tag := sc.src[sc.pos : tagEnd+1]
	closing := strings.Index(sc.src[tagEnd+1:], tag)
	if closing < 0 {
		sc.pos = len(sc.src)
		return true
	}
	sc.pos = tagEnd + 1 + closing + len(tag)
	return true
}
