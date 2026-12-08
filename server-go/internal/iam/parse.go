package iam

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
)

// ParseDocument reads a policy document strictly: no unknown or repeated
// fields, field names in exact case, no data after the document, version 1
// only, and every effect, action and resource valid. The size is checked first.
func ParseDocument(raw []byte) (Document, error) {
	if len(raw) > MaxDocumentBytes {
		return Document{}, documentError(-1, "larger than %d bytes", MaxDocumentBytes)
	}
	value, err := singleValue(raw)
	if err != nil {
		return Document{}, err
	}
	reader := &tokenReader{decoder: json.NewDecoder(bytes.NewReader(value))}
	reader.decoder.UseNumber()
	doc, err := reader.document()
	if err != nil {
		return Document{}, err
	}
	if _, err := compileStatements(doc); err != nil {
		return Document{}, err
	}
	return doc, nil
}

const (
	fieldEffect    = "effect"
	fieldActions   = "actions"
	fieldResources = "resources"
)

type tokenReader struct{ decoder *json.Decoder }

func (r *tokenReader) token() (json.Token, error) {
	token, err := r.decoder.Token()
	if err != nil {
		return nil, documentError(-1, "not valid JSON")
	}
	return token, nil
}

func (r *tokenReader) expect(want json.Delim, what string, statement int) error {
	token, err := r.token()
	if got, isDelim := token.(json.Delim); err != nil || !isDelim || got != want {
		return documentError(statement, "%s must be a JSON %s", what, map[json.Delim]string{'{': "object", '[': "array"}[want])
	}
	return nil
}

// fields reads one object and calls read for each key. A key outside known,
// or one seen twice, is refused; known fields are matched in exact case.
func (r *tokenReader) fields(statement int, known []string, read func(key string) error) error {
	if err := r.expect('{', "the value", statement); err != nil {
		return err
	}
	seen := map[string]bool{}
	for r.decoder.More() {
		keyToken, err := r.token()
		if err != nil {
			return err
		}
		key, _ := keyToken.(string)
		switch {
		case !contains(known, key):
			return documentError(statement, "unknown field %s", quote(key))
		case seen[key]:
			return documentError(statement, "duplicate field %s", quote(key))
		}
		seen[key] = true
		if err := read(key); err != nil {
			return err
		}
	}
	if _, err := r.token(); err != nil {
		return err
	}
	for _, name := range known {
		if !seen[name] {
			return documentError(statement, "missing field %s", quote(name))
		}
	}
	return nil
}

func contains(list []string, want string) bool {
	for _, item := range list {
		if item == want {
			return true
		}
	}
	return false
}

func (r *tokenReader) document() (Document, error) {
	var doc Document
	err := r.fields(-1, []string{"version", "statements"}, func(key string) error {
		if key == "version" {
			return r.version(&doc)
		}
		return r.statements(&doc)
	})
	return doc, err
}

func (r *tokenReader) version(doc *Document) error {
	token, err := r.token()
	if number, isNumber := token.(json.Number); err != nil || !isNumber || number.String() != "1" {
		return documentError(-1, "unknown version: only %d is understood", DocumentVersion)
	}
	doc.Version = DocumentVersion
	return nil
}

func (r *tokenReader) statements(doc *Document) error {
	if err := r.expect('[', "statements", -1); err != nil {
		return err
	}
	for r.decoder.More() {
		if len(doc.Statements) == MaxStatements {
			return documentError(-1, "more than %d statements", MaxStatements)
		}
		statement, err := r.statement(len(doc.Statements))
		if err != nil {
			return err
		}
		doc.Statements = append(doc.Statements, statement)
	}
	_, err := r.token()
	return err
}

func (r *tokenReader) statement(index int) (Statement, error) {
	var statement Statement
	err := r.fields(index, []string{fieldEffect, fieldActions, fieldResources}, func(key string) error {
		switch key {
		case fieldEffect:
			text, err := r.text(index, fieldEffect)
			statement.Effect = Effect(text)
			return err
		case fieldActions:
			list, err := r.list(index, fieldActions)
			statement.Actions = list
			return err
		default:
			list, err := r.list(index, fieldResources)
			statement.Resources = list
			return err
		}
	})
	return statement, err
}

func (r *tokenReader) text(statement int, what string) (string, error) {
	token, err := r.token()
	text, isText := token.(string)
	if err != nil || !isText {
		return "", documentError(statement, "%s must be a string", what)
	}
	return text, nil
}

func (r *tokenReader) list(statement int, what string) ([]string, error) {
	if err := r.expect('[', what, statement); err != nil {
		return nil, err
	}
	items := []string{}
	for r.decoder.More() {
		item, err := r.text(statement, what+" entries")
		if err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	if _, err := r.token(); err != nil {
		return nil, err
	}
	return items, nil
}

// singleValue checks the syntax and that nothing but white space follows the one value.
func singleValue(raw []byte) (json.RawMessage, error) {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	var value json.RawMessage
	if err := decoder.Decode(&value); err != nil {
		return nil, documentError(-1, "not valid JSON")
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return nil, documentError(-1, "trailing data after the document")
	}
	return value, nil
}
