package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/pkg/vault"
)

// The engine keeps the field list of an open subscription and closes it only
// when the permission version changes (EXC-1372). So a change that takes
// something away raises the version.

// documentCloseOwedVaultPath holds a note while a narrowing is not yet told to
// the engine to its end.
func documentCloseOwedVaultPath(projectID string) string {
	return vaultProjectPrefix(projectID) + "documentdb/close-owed"
}

// takingAway runs write. When it takes something away, the version is raised
// before (if that fails nothing is written) and again after, with the engine
// told, so a subscription opened in between is closed too. A write that fails
// part way is treated as done. The second raise does not end with the caller,
// and until it has happened a note says it is owed.
func (s *ProvisioningService) takingAway(ctx context.Context, projectID string, narrows bool, write func() error) error {
	if !narrows {
		return write()
	}
	store, ok := s.documentPermissions.(documentRuleStore)
	if !ok {
		return ErrDocumentPermissionsUnavailable
	}
	if err := store.BumpPermissionVersion(ctx, projectID); err != nil {
		return fmt.Errorf(wrapWithCause, ErrDocumentPermissionsUnavailable, err)
	}
	note := documentCloseOwedVaultPath(projectID)
	if err := s.vault.Put(note, map[string]string{"owed": "true"}); err != nil {
		return fmt.Errorf("note the close owed by %s: %w", projectID, err)
	}
	written := write()
	after, cancel := context.WithTimeout(context.WithoutCancel(ctx), undoDeadline)
	defer cancel()
	err := store.BumpPermissionVersion(after, projectID)
	s.publishPermissionChange(after, projectID, collectionsKey)
	if err != nil {
		return errors.Join(written, fmt.Errorf(wrapWithCause, ErrDocumentPermissionsUnavailable, err))
	}
	// A note that stays costs one more close at the next change.
	if err := s.vault.Delete(note); err != nil {
		s.syncReport("WARN: the note of a close owed by %s is not removed: %v", projectID, err)
	}
	return written
}

// closeOwed says whether an earlier narrowing never got its second raise.
func (s *ProvisioningService) closeOwed(projectID string) (bool, error) {
	_, err := s.vault.Get(documentCloseOwedVaultPath(projectID))
	if errors.Is(err, vault.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read the close owed by %s: %w", projectID, err)
	}
	return true, nil
}

// narrowsWhatIsServed compares next with what is filed and with what the engine
// record holds, which an earlier try may have left wider. An owed close counts.
func (s *ProvisioningService) narrowsWhatIsServed(projectID, next string) (bool, error) {
	filed, err := s.declaredCollections(projectID)
	if err != nil {
		return false, err
	}
	record, err := s.filedDocumentRecord(projectID)
	if err != nil {
		return false, err
	}
	owed, err := s.closeOwed(projectID)
	if err != nil {
		return false, err
	}
	return owed || takesAway(filed, next) || takesAway(record[domain.CredentialCollectionsKey], next), nil
}

// takesAway says whether next serves less than before: a collection, a field or
// a relation gone, or one of another type. A list that cannot be read counts.
func takesAway(before, next string) bool {
	if before == "" {
		return false
	}
	was, errWas := servedParts(before)
	now, errNow := servedParts(next)
	if errWas != nil || errNow != nil {
		return true
	}
	for part, kind := range was {
		if now[part] != kind {
			return true
		}
	}
	return false
}

// servedParts lists what a declaration serves: each collection with its id
// type, each field with its type, each relation with its body.
func servedParts(text string) (map[string]string, error) {
	var declared []map[string]json.RawMessage
	if err := json.Unmarshal([]byte(text), &declared); err != nil {
		return nil, err
	}
	parts := map[string]string{}
	for _, collection := range declared {
		var name string
		if err := json.Unmarshal(collection["name"], &name); err != nil {
			return nil, err
		}
		parsed := parseCollection(collection)
		parts[name] = parsed.idKind
		for field, kind := range parsed.fields {
			parts[name+" field "+field] = kind
		}
		for relation, body := range parsed.relations {
			encoded, err := json.Marshal(body)
			if err != nil {
				return nil, err
			}
			parts[name+" relation "+relation] = string(encoded)
		}
	}
	return parts, nil
}
