package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// One collection switched on or off (EXC-1372). Both change only that entry of
// the declaration, under the project lease, so two callers never drop each
// other's collection.

// documentRuleStore changes a collection's permissions. The store that reads
// them for a declaration also does.
type documentRuleStore interface {
	DeletePermission(ctx context.Context, projectID, table, role, operation string) error
	// ReplaceReadRules puts rules in place of every read rule of table, or changes nothing.
	ReplaceReadRules(ctx context.Context, projectID, table string, rules []domain.TablePermission) error
	BumpPermissionVersion(ctx context.Context, projectID string) error
}

// ErrCollectionAlreadyLive refuses a switch on from a page that no longer shows
// the truth: it would put other fields under rules the caller has not seen.
var ErrCollectionAlreadyLive = errors.New("this collection is switched on already: its fields and read rules were not changed")

const collectionNameRule = "a collection name is letters, digits and underscores, starting with a letter"

// SetDocumentCollection switches one collection on. body is {"id":...,
// "fields":{...}}. It starts with no rule.
func (s *ProvisioningService) SetDocumentCollection(ctx context.Context, projectID, name string, body []byte) error {
	entry := map[string]json.RawMessage{}
	if !collectionNamePattern.MatchString(name) {
		return invalidCollections(collectionNameRule)
	}
	if json.Unmarshal(body, &entry) != nil || entry == nil || entry["name"] != nil {
		return invalidCollections("the body is {\"id\": type, \"fields\": {name: type}}")
	}
	entry["name"], _ = json.Marshal(name)
	return s.changeDeclaration(ctx, projectID, name, entry)
}

// RemoveDocumentCollection switches one collection off and removes its rules.
// Removing the last one files [], which gives the project's SQL tables back.
// Running it again finishes a removal that stopped half way.
func (s *ProvisioningService) RemoveDocumentCollection(ctx context.Context, projectID, name string) error {
	return s.changeDeclaration(ctx, projectID, name, nil)
}

// changeDeclaration adds entry under name, or removes name when entry is nil.
func (s *ProvisioningService) changeDeclaration(ctx context.Context, projectID, name string,
	entry map[string]json.RawMessage) error {
	collections, err := s.changeHeld(ctx, projectID, name, entry)
	if err != nil {
		return err
	}
	s.recordAfterDeclaring(ctx, projectID, collections)
	return nil
}

func (s *ProvisioningService) changeHeld(ctx context.Context, projectID, name string,
	entry map[string]json.RawMessage) (string, error) {
	inst, release, err := s.holdDocumentProject(ctx, projectID)
	if err != nil {
		return "", err
	}
	defer release()
	declared, err := s.declaredList(projectID)
	if err != nil {
		return "", err
	}
	next, was := replaceEntry(declared, name, entry)
	if entry != nil && was {
		return "", s.alreadyLive(ctx, projectID)
	}
	text, err := json.Marshal(next)
	if err != nil {
		return "", fmt.Errorf("encode the declared collections: %w", err)
	}
	if err := validateCollections(string(text)); err != nil {
		return "", err
	}
	if err := s.refuseWhileSQLIsServed(ctx, inst, string(text)); err != nil {
		return "", err
	}
	if err := s.purgeRules(ctx, projectID, rulesToDrop(inst.DatabaseName, name, len(declared) == 0 && entry != nil)); err != nil {
		return "", err
	}
	return string(text), s.fileHeld(ctx, inst, string(text))
}

// alreadyLive refuses, after putting the declaration into the engine record: the
// first try may have stopped between the two. What that takes away from the
// record closes open subscriptions, as any narrowing does.
func (s *ProvisioningService) alreadyLive(ctx context.Context, projectID string) error {
	declared, err := s.declaredCollections(projectID)
	if err != nil {
		return err
	}
	narrows, err := s.narrowsWhatIsServed(projectID, declared)
	if err != nil {
		return err
	}
	if err := s.takingAway(ctx, projectID, narrows, func() error {
		return s.serveRecord(ctx, projectID, declared)
	}); err != nil {
		return err
	}
	return ErrCollectionAlreadyLive
}

// rulesToDrop picks the rules that go on a new switch (a left-over one would
// expose the collection unasked) and on a removal. The first switch is reached
// only with no SQL table and no tracked function left, so every rule then is
// left over: of a dropped table, or of a collection on a restored copy.
func rulesToDrop(database, name string, first bool) func(table string) bool {
	return func(table string) bool { return first || table == database+"."+name }
}

// holdDocumentProject takes the lease of an active DocumentDB project.
func (s *ProvisioningService) holdDocumentProject(ctx context.Context, projectID string) (*domain.DatabaseInstance, func(), error) {
	if s.vault == nil || s.vault.Sealed() {
		return nil, nil, ErrMongoUsersUnavailable
	}
	inst, release, err := s.holdProject(ctx, projectID, OperationMongoUsers, requireActive)
	if err != nil {
		return nil, nil, err
	}
	if !inst.DocumentDB {
		release()
		return nil, nil, ErrNotDocumentDBProject
	}
	return inst, release, nil
}

func (s *ProvisioningService) declaredList(projectID string) ([]map[string]json.RawMessage, error) {
	text, err := s.declaredCollections(projectID)
	if err != nil {
		return nil, err
	}
	declared := []map[string]json.RawMessage{}
	if text == "" {
		return declared, nil
	}
	if err := json.Unmarshal([]byte(text), &declared); err != nil {
		return nil, fmt.Errorf("the filed collections of %s are not a list: %w", projectID, err)
	}
	return declared, nil
}

// replaceEntry returns a new list with entry added (name removed when entry is
// nil), and whether name was in it already.
func replaceEntry(declared []map[string]json.RawMessage, name string,
	entry map[string]json.RawMessage) ([]map[string]json.RawMessage, bool) {
	quoted, _ := json.Marshal(name)
	at := slices.IndexFunc(declared, func(c map[string]json.RawMessage) bool { return string(c["name"]) == string(quoted) })
	next := slices.Clone(declared)
	switch {
	case at < 0 && entry != nil:
		next = append(next, entry)
	case at >= 0 && entry == nil:
		next = slices.Delete(next, at, at+1)
	}
	return next, at >= 0
}

// purgeRules removes every permission on the tables drop picks and tells the engine.
func (s *ProvisioningService) purgeRules(ctx context.Context, projectID string, drop func(string) bool) error {
	purger, ok := s.documentPermissions.(documentRuleStore)
	if !ok {
		return ErrDocumentPermissionsUnavailable
	}
	document, err := s.documentPermissions.Document(ctx, projectID)
	if err != nil {
		return fmt.Errorf(wrapWithCause, ErrDocumentPermissionsUnavailable, err)
	}
	for _, rule := range document.Tables {
		if !drop(rule.Table) {
			continue
		}
		if err := s.purgeRule(ctx, purger, projectID, rule); err != nil {
			return err
		}
	}
	return nil
}

func (s *ProvisioningService) purgeRule(ctx context.Context, purger documentRuleStore, projectID string,
	rule domain.TablePermissions) error {
	definitions := map[string]json.RawMessage{domain.PermissionSelect: rule.Select, domain.PermissionInsert: rule.Insert,
		domain.PermissionUpdate: rule.Update, domain.PermissionDelete: rule.Delete}
	for operation, definition := range definitions {
		if len(definition) == 0 {
			continue
		}
		err := purger.DeletePermission(ctx, projectID, rule.Table, rule.Role, operation)
		if err != nil && !errors.Is(err, storage.ErrPermissionNotFound) {
			return fmt.Errorf("remove the %s rule of %s on %s: %w", operation, rule.Role, rule.Table, err)
		}
		if s.projectEvents != nil {
			s.projectEvents.PublishPolicyChange(ctx, domain.PolicyChangeEvent{ProjectID: projectID,
				Kind: domain.PermissionChangeKind, Resource: rule.Table, PolicyID: rule.Role + "/" + operation, Op: domain.OpChangeDelete})
		}
	}
	return nil
}
