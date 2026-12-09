package schema

import "strings"

var transactionControlWords = map[string]bool{
	"begin": true, "start": true, "commit": true, "end": true,
	"rollback": true, "abort": true, "savepoint": true, "release": true,
}

// HasTransactionControl is a script with a statement of its own that begins, ends or splits a transaction
// (BEGIN, START TRANSACTION, COMMIT, END, ROLLBACK, ABORT, SAVEPOINT, RELEASE, PREPARE TRANSACTION, COMMIT or
// ROLLBACK PREPARED). The script is read once, left to right, the way Postgres lexes it: comments, strings, quoted
// identifiers and dollar-quoted bodies are set aside, so a CASE ... END, a function body or a ";" inside a quote does
// not count, and the END of a BEGIN ATOMIC body (PG14+) is not a statement of its own.
func HasTransactionControl(script string) bool {
	return scanScript(script).transactionControl
}

// IsSingleConcurrentStatement is a script that is one concurrent index build, drop or reindex: the one kind of
// statement Postgres will not run in a transaction block that a migration may still run, on its own.
func IsSingleConcurrentStatement(script string) bool {
	found := scanScript(script)
	return found.statements == 1 && found.concurrentBuild && isSingleConcurrentStatement(script)
}

// ConcurrentBuildIfNotExists is a concurrent build that would skip an index of the same name, even an invalid one
// a failed build left behind.
func ConcurrentBuildIfNotExists(script string) bool {
	found := scanScript(script)
	return found.concurrentBuild && found.ifNotExists
}

// OutsideTransaction names the first statement of a script that Postgres will not run inside a transaction block
// (CONCURRENTLY builds, VACUUM, CREATE or DROP DATABASE or TABLESPACE, ALTER SYSTEM, REINDEX DATABASE or SYSTEM),
// or "" when there is none.
func OutsideTransaction(script string) string {
	return scanScript(script).outsideTransaction
}

type scriptFindings struct {
	transactionControl bool
	outsideTransaction string
	statements         int
	concurrentBuild    bool
	ifNotExists        bool
}

// statementHead is the first words of the statement being read, enough to tell what kind it is.
type statementHead []string

const (
	headWords        = 4
	wordCreate       = "create"
	wordIndex        = "index"
	wordAlter        = "alter"
	wordTable        = "table"
	wordConcurrently = "concurrently"
)

func (h statementHead) add(word string) statementHead {
	if len(h) < headWords {
		return append(h, word)
	}
	return h
}

// opensRoutineBody is a CREATE [OR REPLACE] FUNCTION or PROCEDURE, the only statements whose BEGIN ATOMIC opens a body.
func (h statementHead) opensRoutineBody() bool {
	if len(h) < 2 || h[0] != wordCreate {
		return false
	}
	routine := func(word string) bool { return word == "function" || word == "procedure" }
	if routine(h[1]) {
		return true
	}
	return len(h) == headWords && h[1] == "or" && h[2] == "replace" && routine(h[3])
}

// buildsConcurrently is a statement whose CONCURRENTLY Postgres refuses inside a transaction block: an index build,
// drop or reindex, or a partition detach. REFRESH MATERIALIZED VIEW CONCURRENTLY runs in one, and a name is a name.
func (h statementHead) buildsConcurrently() bool {
	second, third := "", ""
	if len(h) > 2 {
		second, third = h[1], h[2]
	} else if len(h) > 1 {
		second = h[1]
	}
	switch h[0] {
	case wordCreate:
		return second == wordIndex || (second == "unique" && third == wordIndex)
	case "drop":
		return second == wordIndex
	case "reindex":
		return true
	case wordAlter:
		return second == wordTable
	}
	return false
}

// outsideTransaction is what the head of a statement says cannot run in a transaction block, or "".
func (h statementHead) outsideTransaction() string {
	second := ""
	if len(h) > 1 {
		second = h[1]
	}
	switch {
	case h[0] == "vacuum":
		return "VACUUM"
	case h[0] == wordAlter && second == "system":
		return "ALTER SYSTEM"
	case (h[0] == wordCreate || h[0] == "drop") && (second == "database" || second == "tablespace"):
		return strings.ToUpper(h[0] + " " + second)
	case h[0] == "reindex" && (second == "database" || second == "system"):
		return "REINDEX " + strings.ToUpper(second)
	}
	return ""
}

// scriptScan is the state of one left-to-right read of a script.
type scriptScan struct {
	sqlScanner
	found       scriptFindings
	head        statementHead
	atomicDepth int
	parens      int
	previous    string
}

func scanScript(script string) scriptFindings {
	scan := scriptScan{sqlScanner: sqlScanner{src: script}}
	for scan.pos < len(scan.src) && !scan.found.transactionControl {
		scan.step()
	}
	return scan.found
}

func (scan *scriptScan) step() {
	switch c := scan.src[scan.pos]; {
	case scan.skipSpaceAndComments():
	case c == ';':
		scan.pos++
		scan.head, scan.parens, scan.previous = nil, 0, ""
	case c == '(' || c == ')':
		scan.pos++
		scan.parens = max(0, scan.parens+map[byte]int{'(': 1, ')': -1}[c])
		scan.other()
	case isWordStart(c):
		scan.word(scan.readWord())
	default:
		scan.skipQuotedOrByte()
		scan.other()
	}
}

// other marks a token that is no word: the statement has begun, and the word before it no longer precedes the next.
func (scan *scriptScan) other() {
	scan.head, scan.previous = scan.head.add(""), ""
}

func (scan *scriptScan) word(word string) {
	if strings.EqualFold(word, "e") && scan.peek() == '\'' {
		scan.skipSingleQuoted(true)
		scan.other()
		return
	}
	word = strings.ToLower(word)
	position := len(scan.head)
	if position == 0 {
		scan.found.statements++
	}
	scan.head = scan.head.add(word)
	defer func() { scan.previous = word }()
	switch {
	case position == 0 && scan.atomicDepth > 0 && word == "end":
		scan.atomicDepth--
		return
	case position == 0 && transactionControlWords[word], position == 1 && scan.head[0] == "prepare" && word == "transaction":
		scan.found.transactionControl = true
		return
	}
	if scan.found.outsideTransaction == "" && position < 2 {
		scan.found.outsideTransaction = scan.head.outsideTransaction()
	}
	scan.clause(word)
}

// clause notes what a word past the statement's head says: IF NOT EXISTS, a concurrent build, an atomic body.
func (scan *scriptScan) clause(word string) {
	if word == "exists" && scan.previous == "not" && scan.head[0] == wordCreate {
		scan.found.ifNotExists = true
	}
	if word == wordConcurrently && scan.head.buildsConcurrently() {
		scan.found.concurrentBuild = true
		if scan.found.outsideTransaction == "" {
			scan.found.outsideTransaction = "CONCURRENTLY"
		}
	}
	if word == "atomic" && scan.previous == "begin" && scan.parens == 0 && scan.head.opensRoutineBody() {
		scan.atomicDepth++
	}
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
