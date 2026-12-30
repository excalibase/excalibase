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
// the engine to its end. The record sync pays it.
func documentCloseOwedVaultPath(projectID string) string {
	return vaultProjectPrefix(projectID) + "documentdb/close-owed"
}

// takingAway runs write. When it takes something away, the version is raised
// before (if that fails nothing is written) and again after, with the engine
// told, so a subscription opened in between is closed too. A write that fails
// part way is treated as done. The second raise does not end with the caller,
// and until it has happened and the bus has taken the message, a note says it
// is owed.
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
	untold := s.tellNarrowed(after, projectID)
	if err != nil {
		return errors.Join(written, fmt.Errorf(wrapWithCause, ErrDocumentPermissionsUnavailable, err))
	}
	if untold != nil {
		s.syncReport("WARN: the engine is not told of the close owed by %s, the record sync will tell it: %v", projectID, untold)
		return written
	}
	// A note that stays costs one more close at the next change.
	if err := s.vault.Delete(note); err != nil {
		s.syncReport("WARN: the note of a close owed by %s is not removed: %v", projectID, err)
	}
	return written
}

// tellNarrowed has the engine drop its cached record and then close what it
// streams. Without the first, a subscription opened right after the close may
// still be served from the old record. An error means the bus did not take both.
func (s *ProvisioningService) tellNarrowed(ctx context.Context, projectID string) error {
	if s.projectEvents == nil {
		return nil
	}
	for _, event := range []domain.PolicyChangeEvent{
		{ProjectID: projectID, Kind: domain.CredentialChangeKind, Resource: domain.DocumentRecordCredential, Op: domain.OpChangeUpdate},
		{ProjectID: projectID, Kind: domain.PermissionChangeKind, Resource: collectionsKey, Op: domain.OpChangeUpdate},
	} {
		if err := s.projectEvents.PublishConfirmed(ctx, event); err != nil {
			return err
		}
	}
	return nil
}

// payOwedClose tells the engine of a narrowing it was never told of, without
// waiting for the next change: until then an open subscription keeps what was
// taken away. The record is made to serve what is filed first.
func (s *ProvisioningService) payOwedClose(ctx context.Context, projectID string) error {
	if owed, err := s.closeOwed(projectID); err != nil || !owed {
		return err
	}
	_, release, err := s.holdMongoUsers(ctx, projectID)
	if err != nil {
		return err
	}
	defer release()
	// Read again under the lease: a change since the first read may have paid it.
	if owed, err := s.closeOwed(projectID); err != nil || !owed {
		return err
	}
	declared, err := s.declaredCollections(projectID)
	if err != nil {
		return err
	}
	return s.takingAway(ctx, projectID, true, func() error {
		if declared == "" {
			return nil
		}
		return s.serveRecord(ctx, projectID, declared)
	})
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
