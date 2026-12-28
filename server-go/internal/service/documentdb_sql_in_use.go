package service

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// The first declared collection takes a project's SQL tables, SQL rules and
// tracked functions out of its API (EXC-1372), so it is refused while the
// project has any.

// ErrSQLStillServed refuses the first collection of a project whose API serves SQL.
var ErrSQLStillServed = errors.New("this project's API still serves SQL")

const (
	sqlTableMark   = "table:"
	maxSQLShown    = 20
	sqlListBudget  = 30 * time.Second
	sqlInUseAdvice = "The first collection takes them out of the API. Drop or move them and remove their rules, " +
		"or keep the documents in a separate project"
)

// sqlTablesSQL lists what the engine would serve as SQL: tables and views of
// the customer's own schemas. The platform's schemas and what an extension
// owns are not the customer's.
var sqlTablesSQL = `SELECT '` + sqlTableMark + `' || n.nspname || '.' || c.relname
FROM pg_catalog.pg_class c JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
WHERE c.relkind IN ('r','p','v','m','f')
AND n.nspname NOT IN ('auth','excalibase','information_schema','cron')
AND NOT starts_with(n.nspname,'pg_') AND NOT starts_with(n.nspname,'excalibase_') AND NOT starts_with(n.nspname,'documentdb_')
AND NOT EXISTS (SELECT 1 FROM pg_catalog.pg_depend d WHERE d.classid = 'pg_catalog.pg_class'::regclass AND d.objid = c.oid AND d.deptype = 'e')
ORDER BY 1 LIMIT 21`

// DocumentLiveCheck is what Studio asks before it offers the switch.
type DocumentLiveCheck struct {
	// Database is the name a collection's rule is filed under.
	Database      string   `json:"database"`
	SQLTables     []string `json:"sqlTables"`
	SQLRules      []string `json:"sqlRules"`
	RealtimeSetUp bool     `json:"realtimeSetUp"`
}

// DocumentLiveCheck reads what stands in the way of live collections.
func (s *ProvisioningService) DocumentLiveCheck(ctx context.Context, projectID string) (DocumentLiveCheck, error) {
	check := DocumentLiveCheck{SQLTables: []string{}, SQLRules: []string{}}
	inst, err := s.getInstanceBounded(ctx, projectID)
	if err != nil {
		return check, err
	}
	if !inst.DocumentDB {
		return check, ErrNotDocumentDBProject
	}
	if err := requireActive(projectID, inst.Status); err != nil {
		return check, err
	}
	check.Database = inst.DatabaseName
	if check.SQLTables, err = s.sqlTables(ctx, inst); err != nil {
		return check, err
	}
	if check.SQLRules, err = s.sqlRules(ctx, inst); err != nil {
		return check, err
	}
	primary, err := s.currentPrimary(ctx, inst)
	if err != nil {
		return check, err
	}
	check.RealtimeSetUp, err = s.documentDBRealtimeSetUp(ctx, inst.Namespace, primary)
	return check, err
}

func (s *ProvisioningService) sqlTables(ctx context.Context, inst *domain.DatabaseInstance) ([]string, error) {
	run, err := s.primaryPsql(ctx, inst)
	if err != nil {
		return nil, err
	}
	// A database that does not answer must not hold the project's lease.
	ctx, cancel := context.WithTimeout(ctx, min(s.recordBudget(), sqlListBudget))
	defer cancel()
	cmd := documentDBPsql(inst.DatabaseName, sqlTablesSQL)
	out, err := run(ctx, append([]string{cmd[0], "-X", "-At"}, cmd[1:]...), "")
	if err != nil {
		return nil, fmt.Errorf("read the SQL tables of %s: %w", inst.ProjectID, err)
	}
	tables := []string{}
	for line := range strings.Lines(out) {
		if name, ok := strings.CutPrefix(strings.TrimSpace(line), sqlTableMark); ok {
			tables = append(tables, name)
		}
	}
	return tables, nil
}

// sqlRules names the SQL tables with a rule and the tracked functions.
func (s *ProvisioningService) sqlRules(ctx context.Context, inst *domain.DatabaseInstance) ([]string, error) {
	if s.documentPermissions == nil {
		return nil, ErrDocumentPermissionsUnavailable
	}
	document, err := s.documentPermissions.Document(ctx, inst.ProjectID)
	if err != nil {
		return nil, fmt.Errorf(wrapWithCause, ErrDocumentPermissionsUnavailable, err)
	}
	named, seen := []string{}, map[string]bool{}
	add := func(name string) {
		if !seen[name] {
			seen[name] = true
			named = append(named, name)
		}
	}
	for _, rule := range document.Tables {
		if !strings.HasPrefix(rule.Table, inst.DatabaseName+".") {
			add(rule.Table)
		}
	}
	for _, function := range document.Functions {
		add(function.Function)
	}
	return named, nil
}

// refuseWhileSQLIsServed stops the first declaration of a project that still
// serves SQL. Table rules are judged by refuseOrphans; tracked functions are
// refused here. A list that cannot be read refuses: nothing is filed.
func (s *ProvisioningService) refuseWhileSQLIsServed(ctx context.Context, inst *domain.DatabaseInstance, next string) error {
	if !domain.HasDeclaredCollections(next) {
		return nil
	}
	current, err := s.declaredCollections(inst.ProjectID)
	if err != nil || domain.HasDeclaredCollections(current) {
		return err
	}
	tables, err := s.sqlTables(ctx, inst)
	if err != nil {
		return err
	}
	var functions []string
	if s.documentPermissions != nil {
		document, err := s.documentPermissions.Document(ctx, inst.ProjectID)
		if err != nil {
			return fmt.Errorf(wrapWithCause, ErrDocumentPermissionsUnavailable, err)
		}
		for _, function := range document.Functions {
			functions = append(functions, function.Function)
		}
	}
	return sqlStillServed(tables, functions)
}

func sqlStillServed(tables, functions []string) error {
	var found []string
	if len(tables) > 0 {
		found = append(found, "tables "+shown(tables))
	}
	if len(functions) > 0 {
		found = append(found, "functions "+shown(functions))
	}
	if len(found) == 0 {
		return nil
	}
	return fmt.Errorf("%w: %s. %s", ErrSQLStillServed, strings.Join(found, "; "), sqlInUseAdvice)
}

func shown(names []string) string {
	if len(names) > maxSQLShown {
		return strings.Join(names[:maxSQLShown], ", ") + " and more"
	}
	return strings.Join(names, ", ")
}
