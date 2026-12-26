package handler

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/projectdb"
	"github.com/excalibase/provisioning-poc/internal/schema"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/go-chi/chi/v5"
	_ "github.com/lib/pq"
)

const (
	routeTableRows   = "/tables/{tableName}/rows"
	errInvalidBody   = "invalid request body"
	errQueryRequired = "query is required"
)

const invalidProjectIDMessage = "invalid project id"

var errInvalidProjectID = errors.New(invalidProjectIDMessage)

// projectPools hands out a bounded pool per project whose sessions carry the
// platform's statement and lock timeouts (projectdb.Opener).
type projectPools interface {
	Open(ctx context.Context, projectID string) (*sql.DB, error)
	// OpenOwner is the owner's login, the only one that may run the
	// role-management functions.
	OpenOwner(ctx context.Context, projectID string) (*sql.DB, error)
	// OpenMySQL is a MySQL project's pool; a script pool takes several
	// statements per request (EXC-619).
	OpenMySQL(ctx context.Context, projectID string, script bool) (*sql.DB, error)
	// KillMySQLQuery stops a runaway statement from outside its pool.
	KillMySQLQuery(ctx context.Context, db *sql.DB, threadID int64) error
	Evict(projectID string)
	ProjectStatusChanged(projectID, status string)
}

type SchemaHandler struct {
	pools        projectPools
	introspector *schema.Introspector
	mysql        *schema.MySQLCatalog
	instances    storage.InstanceStore
	publisher    PolicyChangePublisher // optional
	extensions   platformExtensions    // optional, see SetPlatformExtensions
	// onProjectStopped ends the project's batched backfills (EXC-935); optional.
	onProjectStopped func(projectID string)
}

// SetPublisher wires the bus this handler announces schema changes on. Leave
// it unset and nothing is announced.
func (h *SchemaHandler) SetPublisher(p PolicyChangePublisher) { h.publisher = p }

// AnnounceSchemaChange publishes policies.{projectId}.changed after a request
// that reshaped the schema. The engine caches a project's schema for thirty
// minutes and evicts it on that subject, so without this a table created here
// is invisible until the TTL runs out (EXC-437).
//
// It sits on the route group rather than in each handler: this surface has
// twenty-odd mutating endpoints and the next one added would have been missed
// the same way the first twenty were.
func (h *SchemaHandler) AnnounceSchemaChange(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet || r.Method == http.MethodHead || h.publisher == nil {
			next.ServeHTTP(w, r)
			return
		}
		recorder := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(recorder, r)
		if recorder.status >= http.StatusMultipleChoices {
			return
		}
		h.publisher.PublishPolicyChange(r.Context(), domain.PolicyChangeEvent{
			ProjectID: chi.URLParam(r, "projectId"),
			Kind:      domain.SchemaChangeKind,
			Op:        domain.OpChangeUpdate,
		})
	})
}

// statusRecorder remembers the status so the announcement is made only for a
// write the database accepted.
type statusRecorder struct {
	http.ResponseWriter
	status      int
	wroteHeader bool
}

func (s *statusRecorder) WriteHeader(code int) {
	if !s.wroteHeader {
		s.status = code
		s.wroteHeader = true
	}
	s.ResponseWriter.WriteHeader(code)
}

// SetInstanceStore lets the handler resolve a project's instance row.
func (h *SchemaHandler) SetInstanceStore(s storage.InstanceStore) { h.instances = s }

// NewSchemaHandler reaches projects through pools, and bounds every
// statement the SQL runner executes by statementTimeout.
func NewSchemaHandler(pools projectPools, statementTimeout time.Duration) *SchemaHandler {
	return &SchemaHandler{
		pools:        pools,
		introspector: schema.NewIntrospector().WithStatementTimeout(statementTimeout),
		mysql:        schema.NewMySQLCatalog().WithStatementTimeout(statementTimeout).WithKiller(pools.KillMySQLQuery),
	}
}

// SetLockPolicy sets how long SQL run from Studio waits for a lock, on
// Postgres and MySQL projects, and how often it is retried.
func (h *SchemaHandler) SetLockPolicy(policy schema.LockPolicy) {
	h.introspector.WithLockPolicy(policy)
	h.mysql.WithLockPolicy(policy)
}

// ProjectDeleting is the teardown hook (service.DeletionObserver). An open
// session stops the tenant's Postgres shutting down, so its namespace never
// terminates and the teardown times out (EXC-431).
func (h *SchemaHandler) ProjectDeleting(projectID string) { h.dropProjectSessions(projectID) }

// CredentialsRotated is the rotation hook (service.CredentialObserver): this
// handler's pools hold the old password, and a rotation ends their sessions.
func (h *SchemaHandler) CredentialsRotated(projectID string) { h.dropProjectSessions(projectID) }

// dropProjectSessions stops the project's backfills and closes its pools.
func (h *SchemaHandler) dropProjectSessions(projectID string) {
	h.stopBackfills(projectID)
	h.pools.Evict(projectID)
}

// ProjectStatusChanged is the pause hook: a paused database is down, and its
// pool must not hold connections against it.
func (h *SchemaHandler) ProjectStatusChanged(projectID, status string) {
	if domain.IsNotServable(status) || status == string(domain.StatusPausing) || status == string(domain.StatusPaused) {
		h.stopBackfills(projectID)
	}
	h.pools.ProjectStatusChanged(projectID, status)
}

// HeldProjects lists the projects this handler holds sessions on.
func (h *SchemaHandler) HeldProjects() []string {
	if holder, ok := h.pools.(interface{ HeldProjects() []string }); ok {
		return holder.HeldProjects()
	}
	return nil
}

// stopBackfills ends the project's batched backfills at once; each keeps its
// place and can be resumed.
func (h *SchemaHandler) stopBackfills(projectID string) {
	if h.onProjectStopped != nil {
		h.onProjectStopped(projectID)
	}
}

// schemaParam is the ?schema= the route (or the group around it) already
// validated with requireValidSchemaParam, public when absent.
func schemaParam(r *http.Request) string {
	s := r.URL.Query().Get("schema")
	if s == "" {
		return "public"
	}
	return s
}

// requireValidSchemaParam refuses an invalid ?schema= rather than letting a
// DROP aimed at another schema land on public.
func requireValidSchemaParam(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s := r.URL.Query().Get("schema"); s != "" {
			if err := schema.ValidateSchemaName(s); err != nil {
				httpError(w, err.Error(), http.StatusBadRequest)
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

// RequireValidSchema is the ?schema= guard for a schema route mounted outside
// RoutesInner, such as the SQL check.
func (h *SchemaHandler) RequireValidSchema(next http.Handler) http.Handler {
	return requireValidSchemaParam(next)
}

// Routes mounts the schema endpoints under a /{projectId} segment. Callers that
// already bind {projectId} (and apply RequireProjectAccess) at the mount should
// use RoutesInner instead so the ownership guard runs where {projectId} exists.
func (h *SchemaHandler) Routes(r chi.Router) {
	r.Route("/{projectId}", func(r chi.Router) {
		r.With(requireValidSchemaParam).Post("/check", h.CheckSQL)
		r.With(requireValidSchemaParam).Post("/api-impact", h.APIImpact)
		h.RoutesInner(r)
	})
}

// RoutesInner registers the schema endpoints relative to an already-bound
// {projectId}. The mount is responsible for RequireProjectAccess (EXC-349).
func (h *SchemaHandler) RoutesInner(r chi.Router) {
	r.Group(func(r chi.Router) {
		r.Use(requireValidSchemaParam)
		h.routes(r)
	})
}

func (h *SchemaHandler) routes(r chi.Router) {
	r.Get("/tables", h.GetTables)
	r.Post("/tables", h.CreateTable)
	r.Patch("/tables/{tableName}", h.UpdateTable)
	r.Delete("/tables/{tableName}", h.DropTable)
	r.Get("/tables/{tableName}/columns", h.GetColumns)
	r.Post("/tables/{tableName}/columns", h.AddColumn)
	r.Patch("/tables/{tableName}/columns/{columnName}", h.AlterColumn)
	r.Delete("/tables/{tableName}/columns/{columnName}", h.DropColumn)
	r.Get("/relationships", h.GetRelationships)
	r.Get("/tables/{tableName}/indexes", h.GetIndexes)
	r.Get("/tables/{tableName}/checks", h.GetCheckConstraints)
	r.Post("/ddl", h.ExecuteDDL)
	r.Post("/query", h.ExecuteQuery)
	r.Get("/connection-test", h.TestConnection)
	r.Get("/roles", h.GetRoles)
	r.Post("/roles", h.CreateRole)
	r.Put("/roles/{roleName}/password", h.SetRolePassword)
	r.Delete("/roles/{roleName}", h.DropRole)
	r.Get("/extensions", h.GetExtensions)
	r.Post("/extensions", h.CreateExtension)
	r.Delete("/extensions/{extName}", h.DropExtension)
	r.Get("/policies", h.GetPolicies)
	r.Post("/policies", h.CreatePolicy)
	r.Delete("/policies/{policyName}", h.DropPolicy)
	r.Get("/functions", h.GetFunctions)
	r.Post("/functions", h.CreateFunction)
	r.Delete("/functions/{funcName}", h.DropFunction)
	r.Get("/triggers", h.GetTriggers)
	r.Post("/triggers", h.CreateTrigger)
	r.Delete("/triggers/{triggerName}", h.DropTrigger)
	r.Post("/indexes", h.CreateIndex)
	r.Delete("/indexes/{indexName}", h.DropIndex)
	r.Get("/types", h.GetTypes)
	r.Get(routeTableRows, h.GetRows)
	r.Post(routeTableRows, h.InsertRow)
	r.Patch(routeTableRows, h.UpdateRow)
	r.Delete(routeTableRows, h.DeleteRow)
	r.Get("/advisors/performance", h.RunPerformanceAdvisor)
	r.Get("/advisors/security", h.RunSecurityAdvisor)
}

// --- Tables ---

func (h *SchemaHandler) GetTables(w http.ResponseWriter, r *http.Request) {
	catalog, db, err := h.catalogFor(r, false)
	if err != nil {
		h.handleDBError(w, err)
		return
	}
	tables, err := catalog.GetTables(r.Context(), db, schemaParam(r))
	if err != nil {
		schemaError(w, err, http.StatusInternalServerError)
		return
	}
	writeJSON(w, tables)
}

func (h *SchemaHandler) GetColumns(w http.ResponseWriter, r *http.Request) {
	catalog, db, err := h.catalogFor(r, false)
	if err != nil {
		h.handleDBError(w, err)
		return
	}
	cols, err := catalog.GetColumns(r.Context(), db, schemaParam(r), chi.URLParam(r, "tableName"))
	if err != nil {
		schemaError(w, err, http.StatusInternalServerError)
		return
	}
	writeJSON(w, cols)
}

func (h *SchemaHandler) GetRelationships(w http.ResponseWriter, r *http.Request) {
	catalog, db, err := h.catalogFor(r, false)
	if err != nil {
		h.handleDBError(w, err)
		return
	}
	rels, err := catalog.GetRelationships(r.Context(), db, schemaParam(r))
	if err != nil {
		schemaError(w, err, http.StatusInternalServerError)
		return
	}
	writeJSON(w, rels)
}

func (h *SchemaHandler) GetIndexes(w http.ResponseWriter, r *http.Request) {
	catalog, db, err := h.catalogFor(r, false)
	if err != nil {
		h.handleDBError(w, err)
		return
	}
	indexes, err := catalog.GetIndexes(r.Context(), db, schemaParam(r), chi.URLParam(r, "tableName"))
	if err != nil {
		schemaError(w, err, http.StatusInternalServerError)
		return
	}
	writeJSON(w, indexes)
}

func (h *SchemaHandler) GetCheckConstraints(w http.ResponseWriter, r *http.Request) {
	catalog, db, err := h.catalogFor(r, false)
	if err != nil {
		h.handleDBError(w, err)
		return
	}
	checks, err := catalog.GetCheckConstraints(r.Context(), db, schemaParam(r), chi.URLParam(r, "tableName"))
	if err != nil {
		schemaError(w, err, http.StatusInternalServerError)
		return
	}
	writeJSON(w, checks)
}

func (h *SchemaHandler) CreateTable(w http.ResponseWriter, r *http.Request) {
	catalog, db, err := h.catalogFor(r, false)
	if err != nil {
		h.handleDBError(w, err)
		return
	}
	var req schema.CreateTableRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httpError(w, errInvalidBody, http.StatusBadRequest)
		return
	}
	if req.Name == "" {
		httpError(w, "name is required", http.StatusBadRequest)
		return
	}
	if err := catalog.CreateTable(r.Context(), db, req); err != nil {
		schemaError(w, err, http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
	json.NewEncoder(w).Encode(map[string]string{"status": "created"})
}

func (h *SchemaHandler) UpdateTable(w http.ResponseWriter, r *http.Request) {
	db, err := h.getDB(chi.URLParam(r, "projectId"))
	if err != nil {
		h.handleDBError(w, err)
		return
	}
	var req schema.UpdateTableRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httpError(w, errInvalidBody, http.StatusBadRequest)
		return
	}
	tableName := chi.URLParam(r, "tableName")
	if err := h.introspector.UpdateTable(r.Context(), db, schemaParam(r), tableName, req); err != nil {
		schemaError(w, err, http.StatusInternalServerError)
		return
	}
	writeJSON(w, map[string]string{"status": "updated"})
}

func (h *SchemaHandler) DropTable(w http.ResponseWriter, r *http.Request) {
	catalog, db, err := h.catalogFor(r, false)
	if err != nil {
		h.handleDBError(w, err)
		return
	}
	tableName := chi.URLParam(r, "tableName")
	cascade := r.URL.Query().Get("cascade") == "true"
	if err := catalog.DropTable(r.Context(), db, schemaParam(r), tableName, cascade); err != nil {
		schemaError(w, err, http.StatusInternalServerError)
		return
	}
	writeJSON(w, map[string]string{"status": "dropped"})
}

// --- Columns ---

func (h *SchemaHandler) AddColumn(w http.ResponseWriter, r *http.Request) {
	catalog, db, err := h.catalogFor(r, false)
	if err != nil {
		h.handleDBError(w, err)
		return
	}
	var req schema.AddColumnRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httpError(w, errInvalidBody, http.StatusBadRequest)
		return
	}
	if req.Name == "" || req.Type == "" {
		httpError(w, "name and type are required", http.StatusBadRequest)
		return
	}
	tableName := chi.URLParam(r, "tableName")
	if err := catalog.AddColumn(r.Context(), db, schemaParam(r), tableName, req); err != nil {
		schemaError(w, err, http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
	json.NewEncoder(w).Encode(map[string]string{"status": "created"})
}

func (h *SchemaHandler) AlterColumn(w http.ResponseWriter, r *http.Request) {
	db, err := h.getDB(chi.URLParam(r, "projectId"))
	if err != nil {
		h.handleDBError(w, err)
		return
	}
	var req schema.AlterColumnRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httpError(w, errInvalidBody, http.StatusBadRequest)
		return
	}
	tableName := chi.URLParam(r, "tableName")
	columnName := chi.URLParam(r, "columnName")
	if err := h.introspector.AlterColumn(r.Context(), db, schemaParam(r), tableName, columnName, req); err != nil {
		schemaError(w, err, http.StatusInternalServerError)
		return
	}
	writeJSON(w, map[string]string{"status": "updated"})
}

func (h *SchemaHandler) DropColumn(w http.ResponseWriter, r *http.Request) {
	catalog, db, err := h.catalogFor(r, false)
	if err != nil {
		h.handleDBError(w, err)
		return
	}
	tableName := chi.URLParam(r, "tableName")
	columnName := chi.URLParam(r, "columnName")
	if err := catalog.DropColumn(r.Context(), db, schemaParam(r), tableName, columnName); err != nil {
		schemaError(w, err, http.StatusInternalServerError)
		return
	}
	writeJSON(w, map[string]string{"status": "dropped"})
}

// --- Internal helpers ---

// indexOfByte returns the index of the first occurrence of sep in s, or -1.
func indexOfByte(s string, sep byte) int {
	for i := 0; i < len(s); i++ {
		if s[i] == sep {
			return i
		}
	}
	return -1
}

// schemaCatalog is what the table editor and SQL runner need from an engine:
// the Postgres introspector or the MySQL catalogue (ADR 0041, EXC-619).
type schemaCatalog interface {
	GetTables(ctx context.Context, db *sql.DB, schemaName string) ([]schema.TableInfo, error)
	GetColumns(ctx context.Context, db *sql.DB, schemaName, table string) ([]schema.ColumnInfo, error)
	GetRelationships(ctx context.Context, db *sql.DB, schemaName string) ([]schema.RelationshipInfo, error)
	GetIndexes(ctx context.Context, db *sql.DB, schemaName, table string) ([]schema.IndexInfo, error)
	GetCheckConstraints(ctx context.Context, db *sql.DB, schemaName, table string) ([]schema.CheckConstraint, error)
	CreateTable(ctx context.Context, db *sql.DB, req schema.CreateTableRequest) error
	DropTable(ctx context.Context, db *sql.DB, schemaName, name string, cascade bool) error
	AddColumn(ctx context.Context, db *sql.DB, schemaName, table string, req schema.AddColumnRequest) error
	DropColumn(ctx context.Context, db *sql.DB, schemaName, table, column string) error
	CreateIndex(ctx context.Context, db *sql.DB, req schema.CreateIndexRequest) error
	DropIndex(ctx context.Context, db *sql.DB, schemaName, name string) error
	GetRows(ctx context.Context, db *sql.DB, schemaName, table string, opts schema.RowQueryOpts) (*schema.RowsResult, error)
	InsertRow(ctx context.Context, db *sql.DB, schemaName, table string, data map[string]interface{}) (*schema.QueryResult, error)
	UpdateRow(ctx context.Context, db *sql.DB, schemaName, table, keyColumn, keyValue string, data map[string]interface{}) error
	DeleteRow(ctx context.Context, db *sql.DB, schemaName, table, keyColumn, keyValue string) error
	ExecuteQuery(ctx context.Context, db *sql.DB, query string) schema.QueryResult
	ExecuteDDL(ctx context.Context, db *sql.DB, ddl string) schema.DDLResult
	ExecuteReadOnlyQuery(ctx context.Context, db *sql.DB, query string) schema.QueryResult
	TestConnection(ctx context.Context, db *sql.DB) bool
}

var (
	_ schemaCatalog = (*schema.Introspector)(nil)
	_ schemaCatalog = (*schema.MySQLCatalog)(nil)
)

// catalogFor picks the request's project engine and opens its pool. A
// script is SQL that may carry several statements (the runner, /ddl).
func (h *SchemaHandler) catalogFor(r *http.Request, script bool) (schemaCatalog, *sql.DB, error) {
	projectID := chi.URLParam(r, "projectId")
	if !isValidID(projectID) {
		return nil, nil, errInvalidProjectID
	}
	mysqlProject, err := h.isMySQL(projectID)
	if err != nil {
		return nil, nil, err
	}
	if !mysqlProject {
		db, err := h.pools.Open(r.Context(), projectID)
		return h.introspector, db, err
	}
	db, err := h.pools.OpenMySQL(r.Context(), projectID, script)
	return h.mysql, db, err
}

// isMySQL reads the project's engine. Without a store the pools decide, and
// the Postgres pool refuses a MySQL project by name.
func (h *SchemaHandler) isMySQL(projectID string) (bool, error) {
	if h.instances == nil {
		return false, nil
	}
	inst, err := h.instances.FindByProjectID(projectID)
	if err != nil {
		return false, fmt.Errorf("read project %s: %w", projectID, err)
	}
	return inst != nil && inst.DBType == domain.MySQL, nil
}

func (h *SchemaHandler) getDB(projectId string) (*sql.DB, error) {
	if !isValidID(projectId) {
		return nil, errInvalidProjectID
	}
	return h.pools.Open(context.Background(), projectId)
}

func (h *SchemaHandler) getOwnerDB(projectId string) (*sql.DB, error) {
	if !isValidID(projectId) {
		return nil, errInvalidProjectID
	}
	return h.pools.OpenOwner(context.Background(), projectId)
}

// errDatabaseLoginMissing is what a customer reads when the platform holds no login for their database.
const errDatabaseLoginMissing = "the sign-in details of this database are missing: contact support"

func (h *SchemaHandler) handleDBError(w http.ResponseWriter, err error) {
	msg := err.Error()
	switch {
	case errors.Is(err, domain.ErrPostgresOnly):
		httpError(w, domain.ErrPostgresOnly.Error(), http.StatusConflict)
	case errors.Is(err, projectdb.ErrNotServable):
		httpError(w, errProjectNotRunning, http.StatusConflict)
	case errors.Is(err, domain.ErrNoDatabase):
		httpError(w, domain.ErrNoDatabase.Error(), http.StatusConflict)
	case strings.Contains(msg, "unknown project"):
		httpError(w, "project not found", http.StatusNotFound)
	case strings.Contains(msg, "sealed"):
		httpError(w, errSecretStoreLocked, http.StatusServiceUnavailable)
	case strings.Contains(msg, "not found"):
		log.Printf("schema db error: %v", err)
		httpError(w, errDatabaseLoginMissing, http.StatusNotFound)
	default:
		log.Printf("schema db error: %v", err)
		if writeIfDatabaseUnable(w, err, http.StatusInternalServerError) {
			return
		}
		writePublicError(w, err, http.StatusInternalServerError)
	}
}
