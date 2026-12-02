package apidiff

import (
	"slices"
	"strings"
)

// Dialect says how SQL is read. Schema is the schema (MySQL: database) the
// snapshot covers: a name qualified with another one is not in it.
type Dialect struct {
	MySQL  bool
	Schema string
}

var (
	Postgres = Dialect{Schema: "public"}
	MySQL    = Dialect{MySQL: true}
)

// In is the dialect reading the named schema.
func (d Dialect) In(schema string) Dialect {
	d.Schema = schema
	return d
}

// Analysis is what SQL does to the schema, as far as it could be read.
// Unchecked lists the statements that change a schema in ways it does not
// understand (or runs SQL it cannot see into): nothing is claimed about them.
type Analysis struct {
	Ops       []Op
	Unchecked []string
}

// Analyze reads the schema changes in sql. It never fails: what it cannot
// read goes to Unchecked.
func Analyze(sql string, d Dialect) Analysis {
	var out Analysis
	for _, statement := range tokenize(sql, d) {
		p := &parser{toks: statement, dialect: d, out: &out}
		p.statement()
	}
	return out
}

type parser struct {
	toks    []token
	at      int
	dialect Dialect
	out     *Analysis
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

func (p *parser) unchecked() {
	words := make([]string, 0, len(p.toks))
	for _, tok := range p.toks {
		words = append(words, tok.text)
	}
	text := strings.Join(words, " ")
	if len(text) > 100 {
		text = text[:100] + "..."
	}
	p.out.Unchecked = append(p.out.Unchecked, text)
}

func (p *parser) add(op Op) { p.out.Ops = append(p.out.Ops, op) }

// name reads a possibly qualified name. Unquoted Postgres names fold to lower
// case. ours is false for a name in another schema.
func (p *parser) name() (name string, ours, ok bool) {
	first, ok := p.part()
	if !ok {
		return "", false, false
	}
	if !p.peek().isPunct(".") {
		return first, true, true
	}
	p.skip()
	second, ok := p.part()
	if !ok {
		return "", false, false
	}
	return second, p.dialect.Schema == "" || strings.EqualFold(first, p.dialect.Schema), true
}

func (p *parser) part() (string, bool) {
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

var harmlessDrops = map[string]bool{"index": true, "trigger": true, "policy": true, "role": true, "user": true,
	"sequence": true, "rule": true}

var harmlessAlters = map[string]bool{"index": true, "sequence": true, "role": true, "user": true, "policy": true,
	"trigger": true, "default": true, "system": true, "rule": true, "publication": true, "subscription": true}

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
		if p.accept("table") {
			p.alterTable()
		} else if !harmlessAlters[p.keyword()] {
			p.unchecked()
		}
	case "rename":
		p.skip()
		if !p.dialect.MySQL || !p.accept("table") || !p.renameTables() {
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
	case p.accept("table"), p.accept("view"), p.acceptAll("materialized", "view"):
		p.dropTables()
	case harmlessDrops[p.keyword()]:
	default:
		p.unchecked()
	}
}

func (p *parser) dropTables() {
	p.acceptAll("if", "exists")
	// CASCADE drops what depends on the table too, which is not followed here.
	if slices.ContainsFunc(p.toks, func(tok token) bool { return tok.keyword() == "cascade" }) {
		p.unchecked()
	}
	for {
		name, ours, ok := p.name()
		if !ok {
			p.unchecked()
			return
		}
		if ours {
			p.add(DropTable{Table: name})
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
		from, ours, ok := p.name()
		if !ok || !p.accept("to") {
			return false
		}
		to, _, ok := p.name()
		if !ok {
			return false
		}
		if ours {
			p.add(RenameTable{Table: from, NewName: to})
		}
		if !p.peek().isPunct(",") {
			return true
		}
		p.skip()
	}
}
