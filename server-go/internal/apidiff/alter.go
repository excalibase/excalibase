package apidiff

// alterTable reads ALTER TABLE [IF EXISTS] [ONLY] name action[, action]...
func (p *parser) alterTable() {
	p.acceptAll("if", "exists")
	p.accept("only")
	table, ours, ok := p.name()
	if !ok {
		p.unchecked()
		return
	}
	for _, action := range p.actions() {
		if !ours {
			continue
		}
		sub := &parser{toks: action, dialect: p.dialect, out: p.out}
		if !sub.action(table) {
			p.unchecked()
		}
	}
}

// actions splits the rest of the statement at commas outside parentheses.
func (p *parser) actions() [][]token {
	var actions [][]token
	var current []token
	depth := 0
	for _, tok := range p.toks[p.at:] {
		switch {
		case tok.isPunct("("):
			depth++
		case tok.isPunct(")"):
			depth--
		case tok.isPunct(",") && depth == 0:
			actions, current = append(actions, current), nil
			continue
		}
		current = append(current, tok)
	}
	return append(actions, current)
}

// harmlessActions change nothing the API is built from.
var harmlessActions = map[string]bool{"owner": true, "enable": true, "disable": true, "force": true, "no": true,
	"validate": true, "cluster": true, "replica": true, "attach": true, "detach": true, "inherit": true,
	"engine": true, "auto_increment": true, "comment": true, "algorithm": true, "lock": true,
	"row_format": true, "charset": true, "character": true, "collate": true, "convert": true}

// action applies one ALTER TABLE action to the table; false when it is not understood.
func (p *parser) action(table string) bool {
	switch word := p.keyword(); word {
	case "add":
		p.skip()
		return p.addAction(table)
	case "drop":
		p.skip()
		return p.dropAction(table)
	case "rename":
		p.skip()
		return p.renameAction(table)
	case "alter":
		p.skip()
		return p.alterColumn(table)
	case "modify", "change":
		if !p.dialect.MySQL {
			return false
		}
		p.skip()
		return p.redefine(table, word == "change")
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
	case "constraint", "foreign":
		return false
	case "primary", "unique", "check", "index", "key", "fulltext", "spatial", "exclude", "partition":
		return true
	}
	p.accept("column")
	p.acceptAll("if", "not", "exists")
	column, ok := p.columnDefinition()
	if ok {
		p.add(AddColumn{Table: table, Column: column})
	}
	return ok
}

func (p *parser) dropAction(table string) bool {
	switch p.keyword() {
	case "constraint", "foreign":
		p.skip()
		p.accept("key")
		p.acceptAll("if", "exists")
		name, _, ok := p.name()
		if ok {
			p.add(DropForeignKey{Table: table, Constraint: name})
		}
		return ok
	case "primary":
		return false
	case "index", "key", "check", "partition":
		return true
	}
	p.accept("column")
	p.acceptAll("if", "exists")
	column, ok := p.part()
	if ok {
		p.add(DropColumn{Table: table, Column: column})
	}
	return ok
}

func (p *parser) renameAction(table string) bool {
	switch p.keyword() {
	case "to", "as":
		p.skip()
		name, _, ok := p.name()
		if ok {
			p.add(RenameTable{Table: table, NewName: name})
		}
		return ok
	case "constraint":
		return false
	case "index", "key":
		return true
	}
	p.accept("column")
	from, ok := p.part()
	if !ok || !p.accept("to") {
		return false
	}
	to, ok := p.part()
	if ok {
		p.add(RenameColumn{Table: table, Column: from, NewName: to})
	}
	return ok
}

// alterColumn reads ALTER [COLUMN] c TYPE | SET/DROP NOT NULL | SET/DROP DEFAULT.
func (p *parser) alterColumn(table string) bool {
	p.accept("column")
	column, ok := p.part()
	if !ok {
		return false
	}
	switch {
	case p.accept("type"), p.acceptAll("set", "data", "type"):
		dataType, element, typed := p.dataType()
		if typed {
			p.add(SetColumnType{Table: table, Column: column, DataType: dataType, ElementType: element})
		}
		return typed
	case p.acceptAll("set", "not", "null"):
		p.add(SetNotNull{Table: table, Column: column})
	case p.acceptAll("drop", "not", "null"):
	case p.acceptAll("drop", "default"):
		p.add(DropDefault{Table: table, Column: column})
	case p.acceptAll("set", "default"):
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
	p.accept("column")
	old, ok := p.part()
	if !ok {
		return false
	}
	newName := old
	if rename {
		if newName, ok = p.part(); !ok {
			return false
		}
	}
	definition, ok := p.definitionOf(newName)
	if ok {
		p.add(RedefineColumn{Table: table, Column: old, Definition: definition})
	}
	return ok
}
