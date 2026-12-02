package apidiff

import (
	"fmt"
	"slices"
	"strings"
)

// Dialect says how SQL is read. Schema is the schema (MySQL: database) the
// snapshot covers: a name qualified with another one is not in it. Without
// it, a qualified name cannot be placed and its statement is left unchecked.
type Dialect struct {
	MySQL  bool
	Schema string
}

var (
	Postgres = Dialect{Schema: defaultSchema}
	MySQL    = Dialect{MySQL: true}
)

// In is the dialect reading the named schema.
func (d Dialect) In(schema string) Dialect {
	d.Schema = schema
	return d
}

// Limits that keep a hostile script cheap to read and its answer small.
const (
	MaxScriptBytes = 1 << 20
	maxOps         = 200
	maxUnchecked   = 20
	excerptLength  = 100
)

// Analysis is what SQL does to the schema, as far as it could be read.
// Statements[i] is the statement, from 1, that Ops[i] comes from. Unchecked
// lists the statements that change a schema in ways it does not understand
// (or run SQL it cannot see into): nothing is claimed about them.
type Analysis struct {
	Ops        []Op
	Statements []int
	Unchecked  []Unread
	skipped    int
	// lastReported is the last statement put in Unchecked, so each is put once.
	lastReported int
}

// Unread is a statement the analysis makes no claim about.
type Unread struct {
	Statement int
	SQL       string
}

// Analyze reads the schema changes in sql. It never fails: what it cannot
// read goes to Unchecked.
func Analyze(sql string, d Dialect) Analysis {
	if len(sql) > MaxScriptBytes {
		return Analysis{Unchecked: []Unread{{Statement: 1, SQL: "the script is over 1 MiB, so none of it was read"}}}
	}
	var out Analysis
	for index, statement := range tokenize(sql, d) {
		p := &parser{toks: statement, whole: statement, dialect: d, out: &out, number: index + 1}
		p.statement()
	}
	if out.skipped > 0 {
		out.Unchecked = append(out.Unchecked, Unread{Statement: out.Unchecked[len(out.Unchecked)-1].Statement,
			SQL: fmt.Sprintf("and %d more statements", out.skipped)})
	}
	return out
}

// parser reads toks, a statement or one part of it (whole).
type parser struct {
	toks, whole []token
	at          int
	dialect     Dialect
	out         *Analysis
	number      int
}

// sub is a parser for one part of the same statement.
func (p *parser) sub(toks []token) *parser {
	return &parser{toks: toks, whole: p.whole, dialect: p.dialect, out: p.out, number: p.number}
}

func (p *parser) done() bool { return p.at >= len(p.toks) }

func (p *parser) peek() token {
	if p.done() {
		return token{kind: tokenPunct}
	}
	return p.toks[p.at]
}

func (p *parser) keyword() string { return p.peek().keyword() }

func (p *parser) skip() { p.at++ }

// accept consumes the keyword when it is next.
func (p *parser) accept(words ...string) bool {
	for _, word := range words {
		if p.keyword() == word {
			p.skip()
			return true
		}
	}
	return false
}

// acceptAll consumes the keywords when they are all next, in order.
func (p *parser) acceptAll(words ...string) bool {
	start := p.at
	for _, word := range words {
		if !p.accept(word) {
			p.at = start
			return false
		}
	}
	return true
}

// unchecked reports the statement once, however many parts of it are unread.
func (p *parser) unchecked() {
	if p.out.lastReported == p.number {
		return
	}
	p.out.lastReported = p.number
	if len(p.out.Unchecked) >= maxUnchecked {
		p.out.skipped++
		return
	}
	p.out.Unchecked = append(p.out.Unchecked, Unread{Statement: p.number, SQL: excerpt(p.whole)})
}

// excerpt is the statement's start, rebuilt from its tokens.
func excerpt(toks []token) string {
	var text strings.Builder
	for _, tok := range toks {
		if text.Len() > 0 {
			text.WriteByte(' ')
		}
		text.WriteString(tok.text)
		if text.Len() > excerptLength {
			return text.String()[:excerptLength] + "..."
		}
	}
	return text.String()
}

// add records op; past maxOps the statement is reported unchecked instead.
func (p *parser) add(op Op) {
	if len(p.out.Ops) >= maxOps {
		p.unchecked()
		return
	}
	p.out.Ops = append(p.out.Ops, op)
	p.out.Statements = append(p.out.Statements, p.number)
}

// qualifiedName is a name as written, with its schema when one is given.
type qualifiedName struct {
	schema, name string
}

// name reads a possibly qualified name. Unquoted Postgres names fold to lower case.
func (p *parser) name() (qualifiedName, bool) {
	first, ok := p.identifier()
	if !ok {
		return qualifiedName{}, false
	}
	if !p.peek().isPunct(".") {
		return qualifiedName{name: first}, true
	}
	p.skip()
	second, ok := p.identifier()
	return qualifiedName{schema: first, name: second}, ok
}

// ours is false for a name in another schema. known is false for a
// qualified name when the dialect is not told its own schema (MySQL: the
// project's database), so the two cannot be compared.
func (p *parser) ours(n qualifiedName) (ours, known bool) {
	switch {
	case n.schema == "":
		return true, true
	case p.dialect.Schema == "":
		return false, false
	}
	return strings.EqualFold(n.schema, p.dialect.Schema), true
}

// staysIn says whether renaming from to to keeps the table in the same
// schema; known is false when that cannot be told without the catalogue.
func (p *parser) staysIn(from, to qualifiedName) (stays, known bool) {
	switch {
	case to.schema == "":
		return true, true
	case p.dialect.Schema != "":
		return strings.EqualFold(to.schema, p.dialect.Schema), true
	case strings.EqualFold(from.schema, to.schema):
		return true, true
	}
	return false, false
}

// renameTo records a rename, or the table leaving the API when it moves to
// another schema; false when where it goes cannot be told.
func (p *parser) renameTo(from, to qualifiedName) bool {
	stays, known := p.staysIn(from, to)
	ours, fromKnown := p.ours(from)
	switch {
	case !known, !fromKnown:
		return false
	case !ours:
	case stays:
		p.add(RenameTable{Table: from.name, NewName: to.name})
	default:
		p.add(DropTable{Table: from.name})
	}
	return true
}

func (p *parser) identifier() (string, bool) {
	tok := p.peek()
	switch tok.kind {
	case tokenQuoted:
		p.skip()
		return tok.text, true
	case tokenWord:
		p.skip()
		if p.dialect.MySQL {
			return tok.text, true
		}
		return strings.ToLower(tok.text), true
	}
	return "", false
}

var harmlessDrops = map[string]bool{kwIndex: true, "trigger": true, "policy": true, "role": true, "user": true,
	"sequence": true, "rule": true}

var harmlessAlters = map[string]bool{kwIndex: true, "sequence": true, "role": true, "user": true, "policy": true,
	"trigger": true, kwDefault: true, "system": true, "rule": true, "publication": true, "subscription": true}

func (p *parser) statement() {
	if slices.ContainsFunc(p.toks, func(tok token) bool { return tok.text == executableComment }) {
		p.unchecked()
		return
	}
	switch p.keyword() {
	case "drop":
		p.skip()
		p.drop()
	case "alter":
		p.skip()
		if p.accept(kwTable) {
			p.alterTable()
		} else if !harmlessAlters[p.keyword()] {
			p.unchecked()
		}
	case "rename":
		p.skip()
		if !p.dialect.MySQL || !p.accept(kwTable) || !p.renameTables() {
			p.unchecked()
		}
	case "create":
		p.skip()
		if p.acceptAll("or", "replace") {
			p.unchecked()
		}
	case "do", "execute", "call":
		p.unchecked()
	}
}

// drop reads what follows DROP.
func (p *parser) drop() {
	switch {
	case p.accept(kwTable), p.accept("view"), p.acceptAll("materialized", "view"):
		p.dropTables()
	case harmlessDrops[p.keyword()]:
	default:
		p.unchecked()
	}
}

func (p *parser) dropTables() {
	p.acceptAll("if", kwExists)
	// CASCADE drops what depends on the table too, which is not followed here.
	if slices.ContainsFunc(p.toks, func(tok token) bool { return tok.keyword() == kwCascade }) {
		p.unchecked()
	}
	for {
		table, ok := p.name()
		if !ok {
			p.unchecked()
			return
		}
		switch ours, known := p.ours(table); {
		case !known:
			p.unchecked()
		case ours:
			p.add(DropTable{Table: table.name})
		}
		if !p.peek().isPunct(",") {
			return
		}
		p.skip()
	}
}

// renameTables reads MySQL's a TO b[, c TO d]; false when it does not parse.
func (p *parser) renameTables() bool {
	for {
		from, ok := p.name()
		if !ok || !p.accept("to") {
			return false
		}
		to, ok := p.name()
		if !ok || !p.renameTo(from, to) {
			return false
		}
		if !p.peek().isPunct(",") {
			return true
		}
		p.skip()
	}
}
