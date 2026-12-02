package apidiff

import "strings"

// typeStops end a data type in a column definition.
var typeStops = map[string]bool{"not": true, "null": true, kwDefault: true, "primary": true, "unique": true,
	"references": true, kwCheck: true, "generated": true, kwConstraint: true, "collate": true,
	kwAutoIncrement: true, "comment": true, "as": true, "using": true, "first": true, "after": true,
	"on": true, "key": true, "set": true, "charset": true, "visible": true, "invisible": true}

var serials = map[string]string{"serial": "integer", "serial4": "integer", "bigserial": "bigint",
	"serial8": "bigint", "smallserial": "smallint", "serial2": "smallint"}

// columnDefinition reads name type [constraints].
func (p *parser) columnDefinition() (Column, bool) {
	name, ok := p.identifier()
	if !ok {
		return Column{}, false
	}
	return p.definitionOf(name)
}

// definitionOf reads a column's type and the constraints that decide whether
// an insert may leave it out.
func (p *parser) definitionOf(name string) (Column, bool) {
	dataType, element, ok := p.dataType()
	if !ok {
		return Column{}, false
	}
	column := Column{Name: name, DataType: dataType, ElementType: element, Nullable: true}
	if base, serial := serials[dataType]; serial {
		column.DataType, column.Nullable, column.HasDefault = base, false, true
	}
	p.constraints(&column)
	return column, true
}

// constraints reads what follows the type, at the top level only: words
// inside a DEFAULT (...) or CHECK (...) are not constraints.
func (p *parser) constraints(column *Column) {
	depth := 0
	for ; !p.done(); p.skip() {
		tok := p.peek()
		switch {
		case tok.isPunct("("):
			depth++
		case tok.isPunct(")"):
			depth--
		case depth > 0:
		case p.acceptNext("not", "null"), p.acceptNext("primary", "key"):
			column.Nullable = false
		case tok.keyword() == "generated":
			column.Nullable, column.HasDefault = false, true
		case tok.keyword() == kwDefault, tok.keyword() == kwAutoIncrement:
			column.HasDefault = true
		}
	}
}

// acceptNext is true when the cursor is at the words; it consumes all but the last.
func (p *parser) acceptNext(words ...string) bool {
	for offset, word := range words {
		if p.at+offset >= len(p.toks) || p.toks[p.at+offset].keyword() != word {
			return false
		}
	}
	p.at += len(words) - 1
	return true
}

// dataType reads a type name up to the first constraint. A sized type loses
// its size, and an array type is ARRAY with its element type, as the catalogs
// show them.
func (p *parser) dataType() (dataType, element string, ok bool) {
	var words []string
	depth, array := 0, false
	for ; !p.done(); p.skip() {
		tok := p.peek()
		switch {
		case tok.isPunct("("):
			depth++
		case tok.isPunct(")"):
			depth--
		case depth > 0:
		case tok.isPunct(",") || typeStops[tok.keyword()]:
			return finishType(words, array)
		case tok.isPunct("["), tok.keyword() == "array":
			array = true
		case tok.kind == tokenWord || tok.kind == tokenQuoted:
			words = append(words, strings.ToLower(tok.text))
		}
	}
	return finishType(words, array)
}

func finishType(words []string, array bool) (dataType, element string, ok bool) {
	var kept []string
	for _, word := range words {
		if word != "unsigned" && word != "signed" && word != "zerofill" {
			kept = append(kept, word)
		}
	}
	base := strings.Join(kept, " ")
	if base == "" {
		return "", "", false
	}
	if array {
		return "ARRAY", base, true
	}
	return base, "", true
}
