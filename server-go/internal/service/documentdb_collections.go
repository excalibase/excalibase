package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/pkg/vault"
)

// The collections a DocumentDB project declares (EXC-930). Documents have no
// schema and the engine never samples them, so a project says which
// collections its API serves and the type of each field. The declaration is
// filed in the vault and put into the project's engine record.

// ErrDocumentCollectionsInvalid is a declaration the engine would refuse.
var ErrDocumentCollectionsInvalid = errors.New("invalid collections declaration")

const (
	maxDeclaredCollections = 200
	collectionsKey         = "collections"
	maxFieldsPerCollection = 200
	objectIDType           = "objectId"
)

var (
	collectionNamePattern = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_]{0,62}$`)
	collectionIDTypes     = []string{objectIDType, "string", "int", "long"}
	collectionFieldTypes  = []string{"string", objectIDType, "int", "long", "double", "boolean", "datetime"}
	collectionKeys        = []string{"name", "id", "fields", "relations"}
	relationKeys          = []string{"to", "field", "mappedBy", "array"}
)

func documentCollectionsVaultPath(projectID string) string {
	return vaultProjectPrefix(projectID) + "documentdb/collections"
}

// DeclaredDocumentCollections is the project's declaration as JSON array text,
// or "" when it has declared nothing.
func (s *ProvisioningService) DeclaredDocumentCollections(projectID string) (string, error) {
	return s.declaredCollections(projectID)
}

func (s *ProvisioningService) declaredCollections(projectID string) (string, error) {
	if s.vault == nil || s.vault.Sealed() {
		return "", ErrMongoUsersUnavailable
	}
	record, err := s.vault.Get(documentCollectionsVaultPath(projectID))
	if errors.Is(err, vault.ErrNotFound) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("read the declared collections of %s: %w", projectID, err)
	}
	return record[collectionsKey], nil
}

// DeclareDocumentCollections files the declaration under the project lease, and
// puts it into the project's engine record when one exists, so it cannot
// interleave with a sync that is filing the record. It needs an active
// DocumentDB project. It makes no record and no login of its own: a record is
// made at registration, or by the sync.
func (s *ProvisioningService) DeclareDocumentCollections(ctx context.Context, projectID, collections string) error {
	if err := validateCollections(collections); err != nil {
		return err
	}
	if err := s.fileDeclaration(ctx, projectID, collections); err != nil {
		return err
	}
	s.recordAfterDeclaring(ctx, projectID, collections)
	return nil
}

func (s *ProvisioningService) fileDeclaration(ctx context.Context, projectID, collections string) error {
	inst, release, err := s.holdDocumentProject(ctx, projectID)
	if err != nil {
		return err
	}
	defer release()
	if err := s.refuseWhileSQLIsServed(ctx, inst, collections); err != nil {
		return err
	}
	return s.fileHeld(ctx, inst, collections, false)
}

// fileHeld judges and files a declaration; the caller holds the project lease.
// switchedOff closes subscriptions even when the list no longer changes, so a
// second try finishes a switch off.
func (s *ProvisioningService) fileHeld(ctx context.Context, inst *domain.DatabaseInstance, collections string, switchedOff bool) error {
	projectID := inst.ProjectID
	if err := s.refuseOrphans(ctx, inst, collections); err != nil {
		return err
	}
	narrows, err := s.narrowsWhatIsServed(projectID, collections)
	if err != nil {
		return err
	}
	return s.takingAway(ctx, projectID, narrows || switchedOff, func() error {
		return s.writeDeclaration(ctx, projectID, collections)
	})
}

func (s *ProvisioningService) writeDeclaration(ctx context.Context, projectID, collections string) error {
	if err := s.vault.Put(documentCollectionsVaultPath(projectID), map[string]string{collectionsKey: collections}); err != nil {
		return fmt.Errorf("file the declared collections of %s: %w", projectID, err)
	}
	return s.serveRecord(ctx, projectID, collections)
}

// serveRecord puts collections into the engine record and tells the engine.
func (s *ProvisioningService) serveRecord(ctx context.Context, projectID, collections string) error {
	changed, err := s.putCollectionsInRecord(projectID, collections)
	if err != nil {
		return err
	}
	if changed {
		s.announceCredentialRotation(ctx, projectID, domain.DocumentRecordCredential)
	}
	return nil
}

// recordAfterDeclaring makes the project's engine record as soon as it has
// something to serve, while the feature is on. The declaration stands whether
// or not this works: a gateway that is not ready is retried by the sync.
func (s *ProvisioningService) recordAfterDeclaring(ctx context.Context, projectID, collections string) {
	if !s.documentEngineOn() || !domain.HasDeclaredCollections(collections) {
		return
	}
	budgeted, cancel := context.WithTimeout(ctx, s.recordBudget())
	defer cancel()
	if _, err := s.EnsureDocumentEngineRecord(budgeted, projectID); err != nil {
		s.syncReport("INFO: DocumentDB engine record of %s is not made yet, the sync will retry: %v", projectID, err)
	}
}

// putCollectionsInRecord changes only the collections of a filed record, and
// says whether it wrote one.
func (s *ProvisioningService) putCollectionsInRecord(projectID, collections string) (bool, error) {
	path := documentRecordVaultPath(projectID)
	record, err := s.vault.Get(path)
	if errors.Is(err, vault.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read the engine record of %s: %w", projectID, err)
	}
	if record[domain.CredentialCollectionsKey] == collections {
		return false, nil
	}
	updated := maps.Clone(record)
	updated[domain.CredentialCollectionsKey] = collections
	if err := s.vault.Put(path, updated); err != nil {
		return false, fmt.Errorf("update the engine record of %s: %w", projectID, err)
	}
	return true, nil
}

func invalidCollections(format string, args ...any) error {
	return fmt.Errorf("%w: "+format, append([]any{ErrDocumentCollectionsInvalid}, args...)...)
}

// validateCollections accepts the collections file's shape and nothing more:
// names, id and field types, relations (checked by the engine itself).
func validateCollections(text string) error {
	var declared []map[string]json.RawMessage
	if !strings.HasPrefix(strings.TrimSpace(text), "[") || json.Unmarshal([]byte(text), &declared) != nil {
		return invalidCollections("not a JSON list of collections")
	}
	if len(declared) > maxDeclaredCollections {
		return invalidCollections("at most %d collections", maxDeclaredCollections)
	}
	seen := map[string]bool{}
	for _, collection := range declared {
		name, err := validateCollection(collection)
		if err != nil {
			return err
		}
		if seen[name] {
			return invalidCollections("collection %s is declared twice", name)
		}
		seen[name] = true
	}
	if err := validateGraphQLNames(declared); err != nil {
		return err
	}
	return validateRelationTargets(declared, seen)
}

// reservedGraphQLNames are the type names the engine's schema owns.
var reservedGraphQLNames = []string{"Query", "SortDirection", "Subscription", "ChangeEvent", "String", "Int", "Float", "Boolean", "ID",
	"Long", "JSON", "Mutation", "StringFilter", "IdFilter", "IntFilter", "LongFilter", "FloatFilter", "BooleanFilter", "DateTimeFilter"}

// validateGraphQLNames refuses what the engine refuses when it builds the schema: a
// collection whose type or root names collide with another's or a built-in.
func validateGraphQLNames(declared []map[string]json.RawMessage) error {
	taken := map[string]bool{}
	for _, name := range reservedGraphQLNames {
		taken[name] = true
	}
	roots := map[string]bool{}
	for _, collection := range declared {
		var name string
		_ = json.Unmarshal(collection["name"], &name)
		typeName := strings.ToUpper(name[:1]) + name[1:]
		derived := []string{typeName, typeName + "Where", typeName + "OrderBy", typeName + "Field", typeName + "CreateInput", typeName + "UpdateInput", typeName + "_InsertResult"}
		for _, derivedName := range derived {
			if taken[derivedName] {
				return invalidCollections("collection %s has a name that collides with another collection or a built-in GraphQL name", name)
			}
			taken[derivedName] = true
		}
		for _, root := range []string{name, name + "ById"} {
			if roots[root] {
				return invalidCollections("collection %s has a name that collides with another collection or a built-in GraphQL name", name)
			}
			roots[root] = true
		}
	}
	return nil
}

type parsedCollection struct {
	idKind    string
	fields    map[string]string
	relations map[string]map[string]json.RawMessage
}

func parseCollection(collection map[string]json.RawMessage) parsedCollection {
	parsed := parsedCollection{idKind: objectIDType}
	if raw, ok := collection["id"]; ok {
		_ = json.Unmarshal(raw, &parsed.idKind)
	}
	_ = json.Unmarshal(collection["fields"], &parsed.fields)
	_ = json.Unmarshal(collection["relations"], &parsed.relations)
	return parsed
}

// validateRelationTargets applies what the engine checks when it starts, so a
// declaration it would refuse is refused here: the target exists, a reference
// field is a declared field of the very kind of the id it points at, and an
// array of ids is not a declared field.
func validateRelationTargets(declared []map[string]json.RawMessage, names map[string]bool) error {
	byName := map[string]parsedCollection{}
	for _, collection := range declared {
		var name string
		_ = json.Unmarshal(collection["name"], &name)
		byName[name] = parseCollection(collection)
	}
	for name, owner := range byName {
		for relation, body := range owner.relations {
			if err := checkRelationAgainstTarget(name+"."+relation, owner, body, byName); err != nil {
				return err
			}
		}
	}
	return nil
}

func checkRelationAgainstTarget(where string, owner parsedCollection, body map[string]json.RawMessage, byName map[string]parsedCollection) error {
	var to, field, mappedBy string
	var array bool
	_ = json.Unmarshal(body["to"], &to)
	_ = json.Unmarshal(body["field"], &field)
	_ = json.Unmarshal(body["mappedBy"], &mappedBy)
	_ = json.Unmarshal(body["array"], &array)
	target, ok := byName[to]
	switch {
	case !ok:
		return invalidCollections("relation %s points at %q, which is not declared", where, to)
	case mappedBy != "":
		return requireIDColumn(where, target.fields[mappedBy], mappedBy, owner.idKind)
	case array:
		if _, declared := owner.fields[field]; declared {
			return invalidCollections("relation %s: %q is a declared field, and an array of ids is not one", where, field)
		}
		return nil
	default:
		return requireIDColumn(where, owner.fields[field], field, target.idKind)
	}
}

func requireIDColumn(where, kind, column, idKind string) error {
	if kind == "" {
		return invalidCollections("relation %s: %q is not a declared field", where, column)
	}
	if kind != idKind {
		return invalidCollections("relation %s: %q is %s but the ids it points at are %s", where, column, kind, idKind)
	}
	return nil
}

func validateCollection(collection map[string]json.RawMessage) (string, error) {
	for key := range collection {
		if !slices.Contains(collectionKeys, key) {
			return "", invalidCollections("unknown key %q", key)
		}
	}
	var name string
	if json.Unmarshal(collection["name"], &name) != nil || !collectionNamePattern.MatchString(name) {
		return "", invalidCollections("a collection name is letters, digits and underscores, starting with a letter")
	}
	if raw, ok := collection["id"]; ok {
		var idType string
		if json.Unmarshal(raw, &idType) != nil || !slices.Contains(collectionIDTypes, idType) {
			return "", invalidCollections("collection %s: id must be one of %v", name, collectionIDTypes)
		}
	}
	fields, err := validateFields(name, collection["fields"])
	if err != nil {
		return "", err
	}
	if raw, ok := collection["relations"]; ok {
		if err := validateRelations(name, raw, fields); err != nil {
			return "", err
		}
	}
	return name, nil
}

func validateFields(collection string, raw json.RawMessage) (map[string]string, error) {
	if raw == nil {
		return nil, nil
	}
	var fields map[string]string
	if json.Unmarshal(raw, &fields) != nil {
		return nil, invalidCollections("collection %s: fields map a name to a type", collection)
	}
	if len(fields) > maxFieldsPerCollection {
		return nil, invalidCollections("collection %s: at most %d fields", collection, maxFieldsPerCollection)
	}
	for field, fieldType := range fields {
		if field == "id" {
			return nil, invalidCollections("collection %s declares a field \"id\": declare the id type with \"id\" instead", collection)
		}
		if !collectionNamePattern.MatchString(field) {
			return nil, invalidCollections("collection %s: field name %q is letters, digits and underscores, starting with a letter", collection, field)
		}
		if !slices.Contains(collectionFieldTypes, fieldType) {
			return nil, invalidCollections("collection %s: field %s has type %q, use one of %v", collection, field, fieldType, collectionFieldTypes)
		}
	}
	return fields, nil
}

func validateRelations(collection string, raw json.RawMessage, fields map[string]string) error {
	var relations map[string]map[string]json.RawMessage
	if json.Unmarshal(raw, &relations) != nil {
		return invalidCollections("collection %s: relations map a name to a declaration", collection)
	}
	if len(relations) > maxFieldsPerCollection {
		return invalidCollections("collection %s: at most %d relations", collection, maxFieldsPerCollection)
	}
	for name, body := range relations {
		if name == "id" || !collectionNamePattern.MatchString(name) {
			return invalidCollections("collection %s: relation name %q is not usable", collection, name)
		}
		if _, clash := fields[name]; clash {
			return invalidCollections("collection %s: relation %s has the name of a field", collection, name)
		}
		if err := validateRelation(collection+"."+name, body); err != nil {
			return err
		}
	}
	return nil
}

// validateRelation mirrors the engine: "to" and exactly one of "field" and
// "mappedBy", and "array" only with "field".
func validateRelation(where string, body map[string]json.RawMessage) error {
	for key := range body {
		if !slices.Contains(relationKeys, key) {
			return invalidCollections("relation %s: unknown key %q", where, key)
		}
	}
	var to, field, mappedBy string
	for key, target := range map[string]*string{"to": &to, "field": &field, "mappedBy": &mappedBy} {
		if raw, ok := body[key]; ok && (json.Unmarshal(raw, target) != nil || !collectionNamePattern.MatchString(*target)) {
			return invalidCollections("relation %s: %s must be a name", where, key)
		}
	}
	_, hasField := body["field"]
	_, hasMappedBy := body["mappedBy"]
	if to == "" || hasField == hasMappedBy {
		return invalidCollections("relation %s needs \"to\" and exactly one of \"field\" and \"mappedBy\"", where)
	}
	if raw, ok := body["array"]; ok {
		var array bool
		if json.Unmarshal(raw, &array) != nil || (array && hasMappedBy) {
			return invalidCollections("relation %s: \"array\" is a boolean and goes with \"field\"", where)
		}
	}
	return nil
}
