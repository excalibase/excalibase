package apidiff

import "strings"

// typeStops end a data type in a column definition.
var typeStops = map[string]bool{"not": true, "null": true, kwDefault: true, kwPrimary: true, "unique": true,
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
	written, ok := p.dataType()
	if !ok {
		return Column{}, false
	}
	column := Column{Name: name, DataType: written.name, ElementType: written.element, Nullable: true}
	if base, serial := serials[written.name]; serial {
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
		case p.acceptNext("not", "null"), p.acceptNext(kwPrimary, "key"):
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

// writtenType is a data type as written: its name, the schema it is
// qualified with, if any, and an array's element type.
type writtenType struct {
	schema, name, element string
}

// dataType reads a type name up to the first constraint. A sized type loses
// its size, and an array type is ARRAY with its element type, as the catalogs
// show them. Unquoted words fold to lower case; a quoted name keeps its case.
func (p *parser) dataType() (writtenType, bool) {
	var words []string
	schema, depth, array := "", 0, false
	for ; !p.done(); p.skip() {
		tok := p.peek()
		switch {
		case tok.isPunct("("):
			depth++
		case tok.isPunct(")"):
			depth--
		case depth > 0:
		case tok.isPunct(",") || typeStops[tok.keyword()]:
			return finishType(schema, words, array)
		case tok.isPunct("["), tok.keyword() == "array":
			array = true
		case tok.isPunct("."):
			schema, words = strings.Join(words, " "), nil
		case tok.kind == tokenWord:
			words = append(words, strings.ToLower(tok.text))
		case tok.kind == tokenQuoted:
			words = append(words, tok.text)
		}
	}
	return finishType(schema, words, array)
}

func finishType(schema string, words []string, array bool) (writtenType, bool) {
	var kept []string
	for _, word := range words {
		if word != "unsigned" && word != "signed" && word != "zerofill" {
			kept = append(kept, word)
		}
	}
	base := strings.Join(kept, " ")
	if base == "" {
		return writtenType{}, false
	}
	if array {
		return writtenType{schema: schema, name: "ARRAY", element: base}, true
	}
	return writtenType{schema: schema, name: base}, true
}
