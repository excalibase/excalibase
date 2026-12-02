package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"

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
)

var (
	collectionNamePattern = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_]{0,63}$`)
	collectionIDTypes     = []string{"objectId", "string", "int", "long"}
	collectionFieldTypes  = []string{"string", "objectId", "int", "long", "double", "boolean", "datetime"}
	collectionKeys        = []string{"name", "id", "fields", "relations"}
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

// DeclareDocumentCollections files the declaration, and puts it into the
// project's engine record when one exists. It makes no record and no login: a
// record is made at registration, or by the sync.
func (s *ProvisioningService) DeclareDocumentCollections(ctx context.Context, projectID, collections string) error {
	if s.vault == nil || s.vault.Sealed() {
		return ErrMongoUsersUnavailable
	}
	inst, err := s.GetInstance(projectID)
	if err != nil {
		return err
	}
	if !inst.DocumentDB {
		return ErrNotDocumentDBProject
	}
	if err := validateCollections(collections); err != nil {
		return err
	}
	if err := s.vault.Put(documentCollectionsVaultPath(projectID), map[string]string{collectionsKey: collections}); err != nil {
		return fmt.Errorf("file the declared collections of %s: %w", projectID, err)
	}
	if err := s.putCollectionsInRecord(projectID, collections); err != nil {
		return err
	}
	s.recordAfterDeclaring(ctx, projectID, collections)
	return nil
}

// recordAfterDeclaring makes the project's engine record as soon as it has
// something to serve, while the feature is on. The declaration stands whether
// or not this works: a gateway that is not ready is retried by the sync.
func (s *ProvisioningService) recordAfterDeclaring(ctx context.Context, projectID, collections string) {
	if !s.documentEngineOn() || !domain.HasDeclaredCollections(collections) {
		return
	}
	if _, err := s.EnsureDocumentEngineRecord(ctx, projectID); err != nil {
		s.syncReport("INFO: DocumentDB engine record of %s is not made yet, the sync will retry: %v", projectID, err)
	}
}

// putCollectionsInRecord changes only the collections of a filed record.
func (s *ProvisioningService) putCollectionsInRecord(projectID, collections string) error {
	path := documentRecordVaultPath(projectID)
	record, err := s.vault.Get(path)
	if errors.Is(err, vault.ErrNotFound) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read the engine record of %s: %w", projectID, err)
	}
	updated := make(map[string]string, len(record))
	for key, value := range record {
		updated[key] = value
	}
	updated[domain.CredentialCollectionsKey] = collections
	if err := s.vault.Put(path, updated); err != nil {
		return fmt.Errorf("update the engine record of %s: %w", projectID, err)
	}
	return nil
}

func invalidCollections(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrDocumentCollectionsInvalid, fmt.Sprintf(format, args...))
}

// validateCollections accepts the collections file's shape and nothing more:
// names, id and field types, relations (checked by the engine itself).
func validateCollections(text string) error {
	var declared []map[string]json.RawMessage
	if err := json.Unmarshal([]byte(text), &declared); err != nil {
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
	if raw, ok := collection["fields"]; ok {
		if err := validateFields(name, raw); err != nil {
			return "", err
		}
	}
	return name, nil
}

func validateFields(collection string, raw json.RawMessage) error {
	var fields map[string]string
	if json.Unmarshal(raw, &fields) != nil {
		return invalidCollections("collection %s: fields map a name to a type", collection)
	}
	for field, fieldType := range fields {
		if !slices.Contains(collectionFieldTypes, fieldType) {
			return invalidCollections("collection %s: field %s has type %q, use one of %v", collection, field, fieldType, collectionFieldTypes)
		}
	}
	return nil
}
