package apidiff

import "strings"

// alterTable reads ALTER TABLE [IF EXISTS] [ONLY] name action[, action]...
func (p *parser) alterTable() {
	p.acceptAll("if", kwExists)
	p.accept("only")
	table, ok := p.name()
	if !ok {
		p.unchecked()
		return
	}
	switch ours, known := p.ours(table); {
	case !known:
		p.unchecked()
		return
	case !ours:
		return
	}
	rest := p.toks[p.at:]
	for len(rest) > 0 {
		end := actionEnd(rest)
		if !p.sub(rest[:end]).action(table) {
			p.unchecked()
		}
		rest = rest[min(end+1, len(rest)):]
	}
}

// actionEnd is where the first action in toks ends: at a comma outside parentheses.
func actionEnd(toks []token) int {
	depth := 0
	for at, tok := range toks {
		switch {
		case tok.isPunct("("):
			depth++
		case tok.isPunct(")"):
			depth--
		case tok.isPunct(",") && depth == 0:
			return at
		}
	}
	return len(toks)
}

// harmlessActions change nothing the API is built from.
var harmlessActions = map[string]bool{"owner": true, "enable": true, "disable": true, "force": true, "no": true,
	"validate": true, "cluster": true, "replica": true, "attach": true, "detach": true, "inherit": true,
	"engine": true, kwAutoIncrement: true, "comment": true, "algorithm": true, "lock": true,
	"row_format": true, "charset": true, "character": true, "collate": true, "convert": true}

// action applies one ALTER TABLE action to the table; false when it is not understood.
func (p *parser) action(table qualifiedName) bool {
	switch word := p.keyword(); word {
	case "add":
		p.skip()
		return p.addAction(table.name)
	case "drop":
		p.skip()
		return p.dropAction(table.name)
	case "rename":
		p.skip()
		return p.renameAction(table)
	case "alter":
		p.skip()
		return p.alterColumn(table.name)
	case "modify", "change":
		if !p.dialect.MySQL {
			return false
		}
		p.skip()
		return p.redefine(table.name, word == "change")
	default:
		return harmlessActions[word] || p.harmlessSet()
	}
}

// harmlessSet is SET TABLESPACE, SET LOGGED and the like; SET SCHEMA is not.
func (p *parser) harmlessSet() bool {
	if !p.accept("set") {
		return false
	}
	return p.keyword() != "schema" && p.keyword() != ""
}

func (p *parser) addAction(table string) bool {
	switch p.keyword() {
	// A second key to the same table renames the relationship fields already there.
	case kwConstraint, "foreign":
		return false
	case "primary", "unique", kwCheck, kwIndex, "key", "fulltext", "spatial", "exclude", "partition":
		return true
	}
	p.accept(kwColumn)
	p.acceptAll("if", "not", kwExists)
	start := p.at
	column, ok := p.columnDefinition()
	if !ok {
		return false
	}
	p.add(AddColumn{Table: table, Column: column})
	return p.sub(p.toks[start:]).inlineKey(table, column.Name)
}

// inlineKey records the key a column's REFERENCES clause adds, which names
// new relationship fields on both tables. MySQL ignores the clause.
func (p *parser) inlineKey(table, column string) bool {
	constraint := table + "_" + column + "_fkey"
	for depth := 0; !p.done(); p.skip() {
		switch {
		case p.peek().isPunct("("):
			depth++
		case p.peek().isPunct(")"):
			depth--
		case depth > 0:
		case p.keyword() == kwConstraint && p.at+1 < len(p.toks):
			constraint = p.toks[p.at+1].text
		case p.keyword() == "references":
			p.skip()
			return p.dialect.MySQL || p.reference(AddForeignKey{Table: table, Column: column, Constraint: constraint})
		}
	}
	return true
}

// reference reads target (column) after REFERENCES into key; false when the
// target column is left to the target's primary key or there are several.
func (p *parser) reference(key AddForeignKey) bool {
	target, ok := p.name()
	if !ok || !p.peek().isPunct("(") {
		return false
	}
	p.skip()
	if key.TargetColumn, ok = p.identifier(); !ok || !p.peek().isPunct(")") {
		return false
	}
	ours, known := p.ours(target)
	if ours {
		key.TargetTable = target.name
		p.add(key)
	}
	return known
}

func (p *parser) dropAction(table string) bool {
	switch p.keyword() {
	case kwConstraint, "foreign":
		p.skip()
		p.accept("key")
		p.acceptAll("if", kwExists)
		name, ok := p.name()
		if !ok {
			return false
		}
		p.add(DropForeignKey{Table: table, Constraint: name.name})
		// Postgres names a primary key <table>_pkey, and CASCADE drops the keys
		// that point at it: neither is followed.
		primaryKey := !p.dialect.MySQL && strings.HasSuffix(name.name, "_pkey")
		return !primaryKey && !p.accept(kwCascade)
	case "primary":
		return false
	case kwIndex, "key", kwCheck, "partition":
		return true
	}
	p.accept(kwColumn)
	p.acceptAll("if", kwExists)
	column, ok := p.identifier()
	if !ok {
		return false
	}
	p.add(DropColumn{Table: table, Column: column})
	// CASCADE drops the views that use the column too, which is not followed.
	return !p.accept(kwCascade)
}

func (p *parser) renameAction(table qualifiedName) bool {
	switch p.keyword() {
	case "to", "as":
		p.skip()
		name, ok := p.name()
		return ok && p.renameTo(table, name)
	case kwConstraint:
		return false
	case kwIndex, "key":
		return true
	}
	p.accept(kwColumn)
	from, ok := p.identifier()
	if !ok || !p.accept("to") {
		return false
	}
	to, ok := p.identifier()
	if ok {
		p.add(RenameColumn{Table: table.name, Column: from, NewName: to})
	}
	return ok
}

// alterColumn reads ALTER [COLUMN] c TYPE | SET/DROP NOT NULL | SET/DROP DEFAULT.
func (p *parser) alterColumn(table string) bool {
	p.accept(kwColumn)
	column, ok := p.identifier()
	if !ok {
		return false
	}
	switch {
	case p.accept("type"), p.acceptAll("set", "data", "type"):
		written, typed := p.dataType()
		if typed {
			p.add(SetColumnType{Table: table, Column: column, DataType: written.name, ElementType: written.element,
				TypeSchema: written.schema})
		}
		return typed
	case p.acceptAll("set", "not", "null"):
		p.add(SetNotNull{Table: table, Column: column})
	case p.acceptAll("drop", "not", "null"):
	case p.acceptAll("drop", kwDefault):
		p.add(DropDefault{Table: table, Column: column})
	case p.acceptAll("set", kwDefault):
		p.add(SetDefault{Table: table, Column: column})
	case p.keyword() == "set" && p.nextIs("statistics", "storage", "compression"):
	default:
		return false
	}
	return true
}

func (p *parser) nextIs(words ...string) bool {
	if p.at+1 >= len(p.toks) {
		return false
	}
	next := p.toks[p.at+1].keyword()
	for _, word := range words {
		if next == word {
			return true
		}
	}
	return false
}

// redefine reads MySQL's MODIFY c definition and CHANGE old new definition.
func (p *parser) redefine(table string, rename bool) bool {
	p.accept(kwColumn)
	old, ok := p.identifier()
	if !ok {
		return false
	}
	newName := old
	if rename {
		if newName, ok = p.identifier(); !ok {
			return false
		}
	}
	definition, ok := p.definitionOf(newName)
	if ok {
		p.add(RedefineColumn{Table: table, Column: old, Definition: definition})
	}
	return ok
}
