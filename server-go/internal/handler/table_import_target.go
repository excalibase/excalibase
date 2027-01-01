package handler

import (
	"context"
	"database/sql"
	"fmt"
	"log"

	"k8s.io/apimachinery/pkg/api/resource"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/importrun"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/excalibase/provisioning-poc/internal/tableimport"
)

// projectImportTarget loads into a project through the schema browser's
// pools: the same excalibase_app login and session timeouts as Studio's SQL
// runner.
type projectImportTarget struct {
	pools     projectPools
	instances storage.InstanceStore
	loader    tableimport.Loader
}

// NewImportTarget shares this handler's pools with the table import.
func (h *SchemaHandler) NewImportTarget(loader tableimport.Loader) TableLoader {
	return &projectImportTarget{pools: h.pools, instances: h.instances, loader: loader}
}

func (t *projectImportTarget) Load(ctx context.Context, projectID string, opts tableimport.Options, src tableimport.RecordReader, estimatedBytes int64, hooks tableimport.Hooks) (tableimport.Result, error) {
	if !isValidID(projectID) {
		return tableimport.Result{}, badRequest(invalidProjectIDMessage)
	}
	db, err := t.pools.Open(ctx, projectID)
	if err != nil {
		return tableimport.Result{}, fmt.Errorf("open project database: %w", err)
	}
	if err := t.checkDisk(ctx, projectID, db, estimatedBytes); err != nil {
		return tableimport.Result{}, err
	}
	return t.loader.Load(ctx, db, opts, src, hooks)
}

// NewImportProbe reads a project's database for an import whose own answer was lost (EXC-1179), through the same
// pools and login the load used.
func (h *SchemaHandler) NewImportProbe() importrun.Probe {
	return &projectImportTarget{pools: h.pools, instances: h.instances}
}

func (t *projectImportTarget) Exists(projectID string) (bool, error) {
	if t.instances == nil {
		return true, nil
	}
	inst, err := t.instances.FindByProjectID(projectID)
	if err != nil {
		return false, fmt.Errorf("find project %s: %w", projectID, err)
	}
	return inst != nil, nil
}

func (t *projectImportTarget) TxStatus(ctx context.Context, projectID, txID string) (string, error) {
	db, err := t.pools.Open(ctx, projectID)
	if err != nil {
		return "", fmt.Errorf("open project database: %w", err)
	}
	return importrun.TxStatus(ctx, db, txID)
}

func (t *projectImportTarget) EndSessions(ctx context.Context, projectID, tag string) error {
	db, err := t.pools.Open(ctx, projectID)
	if err != nil {
		return fmt.Errorf("open project database: %w", err)
	}
	return importrun.EndSessions(ctx, db, tag)
}

// AnnounceImported tells the data API a finished import or migration changed the schema.
func (h *SchemaHandler) AnnounceImported(ctx context.Context, projectID string) {
	if h.publisher == nil {
		return
	}
	h.publisher.PublishPolicyChange(ctx, domain.PolicyChangeEvent{
		ProjectID: projectID, Kind: domain.SchemaChangeKind, Op: domain.OpChangeUpdate,
	})
}

// checkDisk refuses before writing when the import would fill the disk; a
// full Postgres volume stops every write the project makes, not only this one.
func (t *projectImportTarget) checkDisk(ctx context.Context, projectID string, db *sql.DB, estimatedBytes int64) error {
	if t.instances == nil {
		return nil
	}
	inst, err := t.instances.FindByProjectID(projectID)
	if err != nil || inst == nil {
		return fmt.Errorf("find project %s: %w", projectID, err)
	}
	disk := diskBytes(inst.StorageSize)
	if disk == 0 {
		log.Printf("WARN: import into %s: the project has no recorded disk size; relying on Postgres to refuse a full disk", safeLog(projectID))
		return nil
	}
	var used int64
	if err := db.QueryRowContext(ctx, "SELECT pg_database_size(current_database())").Scan(&used); err != nil {
		return fmt.Errorf("read database size: %w", err)
	}
	return tableimport.CheckDiskHeadroom(used, disk, estimatedBytes)
}

// diskBytes reads a Kubernetes quantity such as "5Gi"; 0 when unset or unreadable.
func diskBytes(size string) int64 {
	if size == "" {
		return 0
	}
	quantity, err := resource.ParseQuantity(size)
	if err != nil {
		return 0
	}
	return quantity.Value()
}
