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
	sqlTableMark  = "table:"
	maxSQLShown   = 20
	sqlListBudget = 30 * time.Second
	ownAdvice     = "Drop or move your own tables and untrack your functions, or keep the documents in a separate project"
	// edgeTablePrefix is the schema an edge function's declared tables are made in.
	edgeTablePrefix = "nosql."
	edgeAdvice      = "Tables an edge function made hold its data: keep the documents in a separate project"
)

// sqlTablesSQL lists what the engine would serve as SQL: tables and views of
// the customer's own schemas. The platform's schemas and what an extension
// owns are not the customer's. Edge functions' tables come first, so the cut
// never hides that there is one.
var sqlTablesSQL = `SELECT '` + sqlTableMark + `' || n.nspname || '.' || c.relname
FROM pg_catalog.pg_class c JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
WHERE c.relkind IN ('r','p','v','m','f')
AND n.nspname NOT IN ('auth','excalibase','information_schema','cron')
AND NOT starts_with(n.nspname,'pg_') AND NOT starts_with(n.nspname,'excalibase_') AND NOT starts_with(n.nspname,'documentdb_')
AND NOT EXISTS (SELECT 1 FROM pg_catalog.pg_depend d WHERE d.classid = 'pg_catalog.pg_class'::regclass AND d.objid = c.oid AND d.deptype = 'e')
ORDER BY n.nspname <> 'nosql', 1 LIMIT 21`

// DocumentLiveCheck is what Studio asks before it offers the switch.
type DocumentLiveCheck struct {
	// Database is the name a collection's rule is filed under.
	Database  string   `json:"database"`
	SQLTables []string `json:"sqlTables"`
	// EdgeTables are the tables an edge function made.
	EdgeTables    []string `json:"edgeTables"`
	SQLFunctions  []string `json:"sqlFunctions"`
	RealtimeSetUp bool     `json:"realtimeSetUp"`
	// Advice is what to do about what stands in the way; empty when nothing does.
	Advice string `json:"advice"`
}

// DocumentLiveCheck reads what stands in the way of live collections.
func (s *ProvisioningService) DocumentLiveCheck(ctx context.Context, projectID string) (DocumentLiveCheck, error) {
	check := DocumentLiveCheck{SQLTables: []string{}, EdgeTables: []string{}, SQLFunctions: []string{}}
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
	tables, err := s.sqlTables(ctx, inst)
	if err != nil {
		return check, err
	}
	check.SQLTables, check.EdgeTables = splitEdgeTables(tables)
	if check.SQLFunctions, err = s.trackedFunctions(ctx, inst.ProjectID); err != nil {
		return check, err
	}
	check.Advice = sqlAdvice(check.SQLTables, check.SQLFunctions, check.EdgeTables)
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

// trackedFunctions names the project's tracked functions. A table's rule blocks
// nothing by itself: the table does, and the rule of a table that is gone is
// removed by the first switch.
func (s *ProvisioningService) trackedFunctions(ctx context.Context, projectID string) ([]string, error) {
	if s.documentPermissions == nil {
		return nil, ErrDocumentPermissionsUnavailable
	}
	document, err := s.documentPermissions.Document(ctx, projectID)
	if err != nil {
		return nil, fmt.Errorf(wrapWithCause, ErrDocumentPermissionsUnavailable, err)
	}
	named := []string{}
	for _, function := range document.Functions {
		named = append(named, function.Function)
	}
	return named, nil
}

func splitEdgeTables(tables []string) (own, edge []string) {
	own, edge = []string{}, []string{}
	for _, table := range tables {
		if strings.HasPrefix(table, edgeTablePrefix) {
			edge = append(edge, table)
		} else {
			own = append(own, table)
		}
	}
	return own, edge
}

// refuseWhileSQLIsServed stops the first declaration of a project that still
// serves SQL: a table, a view or a tracked function. A list that cannot be read refuses: nothing is filed.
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
	functions := []string{}
	if s.documentPermissions != nil {
		if functions, err = s.trackedFunctions(ctx, inst.ProjectID); err != nil {
			return err
		}
	}
	return sqlStillServed(tables, functions)
}

func sqlStillServed(tables, functions []string) error {
	own, edge := splitEdgeTables(tables)
	var found []string
	if len(own) > 0 {
		found = append(found, "tables "+shown(own))
	}
	if len(functions) > 0 {
		found = append(found, "functions "+shown(functions))
	}
	if len(edge) > 0 {
		found = append(found, "tables an edge function made "+shown(edge))
	}
	if len(found) == 0 {
		return nil
	}
	return fmt.Errorf("%w: %s. The first collection takes them out of the API. %s",
		ErrSQLStillServed, strings.Join(found, "; "), sqlAdvice(own, functions, edge))
}

// sqlAdvice is the one place that says what to do about what blocks the first
// collection. An edge function's table blocks whatever else is dropped.
func sqlAdvice(own, functions, edge []string) string {
	switch {
	case len(edge) > 0:
		return edgeAdvice
	case len(own)+len(functions) > 0:
		return ownAdvice
	}
	return ""
}

func shown(names []string) string {
	if len(names) > maxSQLShown {
		return strings.Join(names[:maxSQLShown], ", ") + " and more"
	}
	return strings.Join(names, ", ")
}
