package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/excalibase/provisioning-poc/internal/docperm"
	"github.com/excalibase/provisioning-poc/internal/domain"
)

// EXC-930: the engine refuses a permission document that names something a
// DocumentDB project did not declare, and it refuses it at build time, so the
// project answers 503 until someone finds the rule. The platform therefore
// judges a permission against the declared collections when it is saved, and a
// declaration against the permissions already saved, with the engine's own
// rules (package docperm). These checks apply only where the engine serves the
// project's documents: the feature on, a DocumentDB project, and at least one
// collection declared.

var (
	// ErrOrphanedPermissions is a declaration that would leave saved permissions
	// the engine refuses. A declaration never edits permissions: remove or fix
	// the rules first.
	ErrOrphanedPermissions = errors.New("the declaration would leave permissions the engine refuses")
	// ErrDocumentPermissionsUnavailable is a declaration the platform cannot
	// judge for want of the saved permissions; it files nothing.
	ErrDocumentPermissionsUnavailable = errors.New("the saved permissions could not be read to check the declaration")
)

const readProjectFailed = "read project %s: %w"

// maxOrphansListed bounds the rules one refusal spells out.
const maxOrphansListed = 10

// DocumentPermissionSource reads a project's saved permissions.
type DocumentPermissionSource interface {
	Document(ctx context.Context, projectID string) (*domain.PermissionDocument, error)
}

// OrphanedPermissionsError lists the saved rules a declaration would leave
// refused by the engine.
type OrphanedPermissionsError struct {
	Rules []*docperm.RuleError
}

func (e *OrphanedPermissionsError) Error() string {
	shown := e.Rules[:min(len(e.Rules), maxOrphansListed)]
	reasons := make([]string, 0, len(shown))
	for _, rule := range shown {
		reasons = append(reasons, rule.Error())
	}
	more := ""
	if extra := len(e.Rules) - len(shown); extra > 0 {
		more = fmt.Sprintf("; and %d more", extra)
	}
	return fmt.Sprintf("%s: %d rule(s) would be refused when the engine builds the project: %s%s. "+
		"The declaration does not change permissions: remove or correct those rules, then declare again",
		ErrOrphanedPermissions.Error(), len(e.Rules), strings.Join(reasons, "; "), more)
}

func (e *OrphanedPermissionsError) Is(target error) bool { return target == ErrOrphanedPermissions }

// SetDocumentPermissions wires the saved permissions a declaration is judged against.
func (s *ProvisioningService) SetDocumentPermissions(source DocumentPermissionSource) {
	s.documentPermissions = source
}

// CheckDocumentPermission judges one permission of a project against its
// declared collections. applies is false when the engine does not serve the
// project's documents, where the permission is judged against the database
// instead.
func (s *ProvisioningService) CheckDocumentPermission(ctx context.Context, projectID, table, role, operation string,
	definition json.RawMessage) (applies bool, err error) {
	if !s.documentEngineOn() {
		return false, nil
	}
	inst, err := s.store.FindByProjectID(projectID)
	if err != nil {
		return false, fmt.Errorf(readProjectFailed, projectID, err)
	}
	if inst == nil || !inst.DocumentDB {
		return false, nil
	}
	declared, err := s.declaredCollections(projectID)
	if err != nil || !domain.HasDeclaredCollections(declared) {
		return false, err
	}
	catalog, err := docperm.ParseCatalog(inst.DatabaseName, declared)
	if err != nil {
		return true, err
	}
	return true, catalog.Check(table, role, operation, definition)
}

// refuseOrphans stops a declaration that would leave a saved rule the engine
// refuses. An empty declaration serves no documents, so it leaves the rules alone.
func (s *ProvisioningService) refuseOrphans(ctx context.Context, inst *domain.DatabaseInstance, collections string) error {
	if !s.documentEngineOn() || !domain.HasDeclaredCollections(collections) {
		return nil
	}
	if s.documentPermissions == nil {
		return ErrDocumentPermissionsUnavailable
	}
	catalog, err := docperm.ParseCatalog(inst.DatabaseName, collections)
	if err != nil {
		return invalidCollections("%v", err)
	}
	document, err := s.documentPermissions.Document(ctx, inst.ProjectID)
	if err != nil {
		return fmt.Errorf(wrapWithCause, ErrDocumentPermissionsUnavailable, err)
	}
	refused := refusedRules(catalog, document.Tables)
	if len(refused) == 0 {
		return nil
	}
	return &OrphanedPermissionsError{Rules: sortedRules(refused)}
}

// refusedRules are the saved rules the engine would refuse against the catalog.
func refusedRules(catalog *docperm.Catalog, tables []domain.TablePermissions) []*docperm.RuleError {
	var refused []*docperm.RuleError
	for _, entry := range tables {
		for operation, definition := range map[string]json.RawMessage{
			"select": entry.Select, "insert": entry.Insert, "update": entry.Update, "delete": entry.Delete} {
			var rule *docperm.RuleError
			if len(definition) > 0 && errors.As(catalog.Check(entry.Table, entry.Role, operation, definition), &rule) {
				refused = append(refused, rule)
			}
		}
	}
	return refused
}

// sortedRules makes a refusal read the same every time.
func sortedRules(rules []*docperm.RuleError) []*docperm.RuleError {
	sort.Slice(rules, func(i, j int) bool {
		return rules[i].Table+"/"+rules[i].Role+"/"+rules[i].Operation < rules[j].Table+"/"+rules[j].Role+"/"+rules[j].Operation
	})
	return rules
}
