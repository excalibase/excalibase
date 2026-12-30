package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// Who reads a live collection (EXC-1372). The rules are worked out here from
// what is stored, under the project lease, never from a page's older list.

// ErrCollectionNotLive is a choice for a collection that is not switched on.
var ErrCollectionNotLive = errors.New("this collection is not switched on")

// readerRoles are the roles each choice lets read every document. A secret key
// needs no rule.
var readerRoles = map[string][]string{"nobody": {}, "users": {"user"}, "public": {"anon", "user"}}

const readEverything = `{"filter":{},"columns":"*"}`

// SetDocumentReaders replaces every read rule of a live collection with the
// rules of the choice: nobody, users or public.
func (s *ProvisioningService) SetDocumentReaders(ctx context.Context, projectID, name, readers string) error {
	roles, known := readerRoles[readers]
	if !known {
		return invalidCollections("readers is nobody, users or public")
	}
	inst, release, err := s.holdDocumentProject(ctx, projectID)
	if err != nil {
		return err
	}
	defer release()
	declared, err := s.declaredList(projectID)
	if err != nil {
		return err
	}
	quoted, _ := json.Marshal(name)
	if !slices.ContainsFunc(declared, func(c map[string]json.RawMessage) bool { return string(c["name"]) == string(quoted) }) {
		return ErrCollectionNotLive
	}
	return s.replaceReaders(ctx, projectID, inst.DatabaseName+"."+name, roles)
}

func (s *ProvisioningService) replaceReaders(ctx context.Context, projectID, table string, roles []string) error {
	store, ok := s.documentPermissions.(documentRuleStore)
	if !ok {
		return ErrDocumentPermissionsUnavailable
	}
	rules := make([]domain.TablePermission, 0, len(roles))
	for _, role := range roles {
		rules = append(rules, domain.TablePermission{ProjectID: projectID, Table: table, Role: role,
			Operation: domain.PermissionSelect, Definition: json.RawMessage(readEverything)})
	}
	if err := store.ReplaceReadRules(ctx, projectID, table, rules); err != nil {
		return fmt.Errorf("set who reads %s: %w", table, err)
	}
	s.publishPermissionChange(ctx, projectID, table)
	return nil
}

func (s *ProvisioningService) publishPermissionChange(ctx context.Context, projectID, resource string) {
	if s.projectEvents != nil {
		s.projectEvents.PublishPolicyChange(ctx, domain.PolicyChangeEvent{ProjectID: projectID,
			Kind: domain.PermissionChangeKind, Resource: resource, Op: domain.OpChangeUpdate})
	}
}
