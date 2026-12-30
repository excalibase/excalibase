package service

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
)

// The fields of a live collection, changed where they are (EXC-1399). The call
// names only what changes and is applied to what is stored, under the project
// lease, so two admins never undo each other. Adding closes nobody; taking a
// field away closes open subscriptions, like any narrowing.

// ErrFieldDeclaredOtherwise refuses an added field that is declared already
// with another type.
var ErrFieldDeclaredOtherwise = errors.New("a field is declared already with another type: reload the page, then change its type")

const (
	fieldChangeShape = `the body is {"add":{name:type},"remove":[name]}`
	fieldsKey        = "fields"
)

type fieldChange struct {
	Add    map[string]string `json:"add"`
	Remove []string          `json:"remove"`
}

func parseFieldChange(body []byte) (fieldChange, error) {
	var change fieldChange
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&change) != nil || decoder.Decode(&struct{}{}) != io.EOF || len(change.Add)+len(change.Remove) == 0 {
		return change, invalidCollections(fieldChangeShape)
	}
	return change, nil
}

// ChangeDocumentFields adds and removes fields of one live collection. A name
// in both gets the new type.
func (s *ProvisioningService) ChangeDocumentFields(ctx context.Context, projectID, name string, body []byte) error {
	if !collectionNamePattern.MatchString(name) {
		return invalidCollections("a collection name is letters, digits and underscores, starting with a letter")
	}
	change, err := parseFieldChange(body)
	if err != nil {
		return err
	}
	collections, err := s.changeFieldsHeld(ctx, projectID, name, change)
	if err != nil {
		return err
	}
	s.recordAfterDeclaring(ctx, projectID, collections)
	return nil
}

func (s *ProvisioningService) changeFieldsHeld(ctx context.Context, projectID, name string, change fieldChange) (string, error) {
	inst, release, err := s.holdDocumentProject(ctx, projectID)
	if err != nil {
		return "", err
	}
	defer release()
	declared, err := s.declaredList(projectID)
	if err != nil {
		return "", err
	}
	next, err := withChangedFields(declared, name, change)
	if err != nil {
		return "", err
	}
	text, err := json.Marshal(next)
	if err != nil {
		return "", fmt.Errorf("encode the declared collections: %w", err)
	}
	if err := validateCollections(string(text)); err != nil {
		return "", err
	}
	return string(text), s.fileHeld(ctx, inst, string(text))
}

// withChangedFields returns a new list in which name's fields are changed.
func withChangedFields(declared []map[string]json.RawMessage, name string,
	change fieldChange) ([]map[string]json.RawMessage, error) {
	quoted, _ := json.Marshal(name)
	at := slices.IndexFunc(declared, func(c map[string]json.RawMessage) bool { return string(c["name"]) == string(quoted) })
	if at < 0 {
		return nil, ErrCollectionNotLive
	}
	fields := map[string]string{}
	maps.Copy(fields, parseCollection(declared[at]).fields)
	for _, field := range change.Remove {
		delete(fields, field)
	}
	for field, kind := range change.Add {
		if was, taken := fields[field]; taken && was != kind {
			return nil, fmt.Errorf("%w (%q is %s)", ErrFieldDeclaredOtherwise, field, was)
		}
		fields[field] = kind
	}
	encoded, err := json.Marshal(fields)
	if err != nil {
		return nil, fmt.Errorf("encode the fields of %s: %w", name, err)
	}
	entry := maps.Clone(declared[at])
	entry[fieldsKey] = encoded
	next := slices.Clone(declared)
	next[at] = entry
	return next, nil
}
