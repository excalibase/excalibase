package service

import (
	"context"
	"errors"
	"fmt"
	"log"
	"path/filepath"
	"slices"
	"sort"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/schema"
	"github.com/excalibase/provisioning-poc/internal/security"
)

// MigrationHistoryCopier carries a project's migration history onto a
// restored copy. A backup does not bring it (EXC-639).
type MigrationHistoryCopier interface {
	CopyMigrationHistory(ctx context.Context, sourceID, targetID string) error
}

// ErrMigrationHistoryNotConfigured refuses a restore when the platform has no
// way to carry the source's migration history to the copy.
var ErrMigrationHistoryNotConfigured = errors.New("restore: the source's migration history cannot be carried to the copy")

// MigrationHistoryStore keeps tenant migration records in the platform database,
// where every replica sees them. Lists answer in id order, which is application order.
type MigrationHistoryStore interface {
	// Insert adds a record and reports false when its (project, id) is taken.
	Insert(ctx context.Context, record domain.MigrationRecord) (bool, error)
	List(ctx context.Context, projectID string) ([]domain.MigrationRecord, error)
	// ImportAll adds every record not yet held, in one transaction, and returns how many were new.
	ImportAll(ctx context.Context, records []domain.MigrationRecord) (int, error)
	// ReplaceAll makes records, owned by projectID, the whole history of projectID, in one transaction.
	ReplaceAll(ctx context.Context, projectID string, records []domain.MigrationRecord) error
	// Get is one record, or nil when the project holds none under that id.
	Get(ctx context.Context, projectID, id string) (*domain.MigrationRecord, error)
	// Settle replaces a RUNNING record by its final form. It reports false, writing nothing, when the row is
	// missing or no longer RUNNING: the first settlement stays.
	Settle(ctx context.Context, record domain.MigrationRecord) (bool, error)
	// SettleRead is Settle for a settler that is not the run: it also writes nothing when the row no longer holds
	// readTransactionID, which is empty for a row that held none.
	SettleRead(ctx context.Context, record domain.MigrationRecord, readTransactionID string) (bool, error)
	// SaveTransaction writes on a RUNNING record the transaction whose COMMIT is about to be sent, and nothing else;
	// false means the record is no longer RUNNING.
	SaveTransaction(ctx context.Context, projectID, id string, transactionID, database string) (bool, error)
	// Resolve replaces a record whose outcome is unknown with what the database has since said; false means it no
	// longer is unknown.
	Resolve(ctx context.Context, record domain.MigrationRecord) (bool, error)
	// Heartbeat moves the heartbeat of a RUNNING record, and reports false when the row is no longer RUNNING.
	Heartbeat(ctx context.Context, projectID, id string, at time.Time) (bool, error)
	// ListRunning is every RUNNING record of every project.
	ListRunning(ctx context.Context) ([]domain.MigrationRecord, error)
}

// maxIDAttempts bounds the search for a free id among migrations recorded in the same nanosecond.
const maxIDAttempts = 1000

// MigrationHistory is a project's migration history. The table holds it; the
// files an earlier release kept under the data dir are still read for one
// release, because during a rolling deploy the old pod keeps writing them.
type MigrationHistory struct {
	table  MigrationHistoryStore
	legacy legacyMigrationFiles
}

func NewMigrationHistory(table MigrationHistoryStore, legacyRoot string) *MigrationHistory {
	return &MigrationHistory{table: table, legacy: legacyMigrationFiles{root: legacyRoot}}
}

// Record gives record the first free id at or after now and stores it without ever
// replacing another record. Ids are mig-<yyyymmdd-hhmmss>-<nanoseconds, 9 digits>, so id order is
// application order, and second-precision ids written before EXC-605 still sort by their time.
// A record that already holds an id is a retry: when that id is stored and is this very record,
// the earlier save landed and nothing more is written. A failed save leaves the id on the record
// for that retry; the caller clears it when it gives up.
func (h *MigrationHistory) Record(ctx context.Context, now time.Time, record *domain.MigrationRecord) error {
	if record.ID != "" {
		if saved, err := h.retrySave(ctx, record); err != nil || saved {
			return err
		}
	}
	stamp := now.Format("20060102-150405")
	nanos := now.Nanosecond()
	for attempt := 0; attempt < maxIDAttempts; attempt++ {
		record.ID = fmt.Sprintf("mig-%s-%09d", stamp, nanos+attempt)
		inserted, err := h.table.Insert(ctx, *record)
		if err != nil {
			return fmt.Errorf("save migration record %s: %w", record.ID, err)
		}
		if inserted {
			return nil
		}
	}
	record.ID = ""
	return fmt.Errorf("no free migration id at %s", stamp)
}

// retrySave stores record under the id it holds, and says whether it is stored: false means the id is another record's.
func (h *MigrationHistory) retrySave(ctx context.Context, record *domain.MigrationRecord) (bool, error) {
	inserted, err := h.table.Insert(ctx, *record)
	if err != nil {
		return false, fmt.Errorf("save migration record %s: %w", record.ID, err)
	}
	if inserted {
		return true, nil
	}
	return h.alreadySaved(ctx, record)
}

// alreadySaved is whether the table holds record under its own id, with the same version, checksum and status. A table
// that cannot be read is an error, not a "no": the caller tries again with the same id and never starts a second record.
func (h *MigrationHistory) alreadySaved(ctx context.Context, record *domain.MigrationRecord) (bool, error) {
	rows, err := h.table.List(ctx, record.ProjectID)
	if err != nil {
		return false, fmt.Errorf("read migration record %s: %w", record.ID, err)
	}
	for _, row := range rows {
		if row.ID == record.ID {
			return row.Version == record.Version && row.Checksum == record.Checksum && row.Status == record.Status, nil
		}
	}
	return false, nil
}

// List is the table's records and the legacy files', once per id (the table's copy wins), in id order.
func (h *MigrationHistory) List(ctx context.Context, projectID string) ([]domain.MigrationRecord, error) {
	rows, err := h.table.List(ctx, projectID)
	if err != nil {
		return nil, fmt.Errorf("read migration history of %s: %w", projectID, err)
	}
	files, err := h.legacy.records(projectID)
	if err != nil {
		return nil, err
	}
	return mergeByID(rows, files), nil
}

func mergeByID(preferred, other []domain.MigrationRecord) []domain.MigrationRecord {
	held := make(map[string]bool, len(preferred))
	merged := make([]domain.MigrationRecord, 0, len(preferred)+len(other))
	for _, record := range preferred {
		held[record.ID] = true
		merged = append(merged, record)
	}
	for _, record := range other {
		if !held[record.ID] {
			merged = append(merged, record)
		}
	}
	sort.SliceStable(merged, func(i, j int) bool { return merged[i].ID < merged[j].ID })
	return merged
}

// ImportLegacy moves the files an earlier release wrote into the table, once per record: a
// record the table holds is left alone, so running it again changes nothing. A file that holds no
// record (the old writer created the file before writing it, so an empty one is likely) must not
// keep provisioning from booting: it is logged as an error and moved to <root>/quarantine/migrations.
func (h *MigrationHistory) ImportLegacy(ctx context.Context) (int, error) {
	records, bad, err := h.legacy.allRecords()
	if err != nil {
		return 0, err
	}
	for _, file := range bad {
		if err := h.legacy.quarantine(file); err != nil {
			log.Printf("ERROR: legacy migration record %s/%s is unreadable and could not be moved aside: %v", file.project, file.name, err)
			continue
		}
		log.Printf("ERROR: legacy migration record %s/%s is unreadable; moved to %s", file.project, file.name, filepath.Join(h.legacy.root, "quarantine", "migrations", file.project))
	}
	if len(records) == 0 {
		return 0, nil
	}
	imported, err := h.table.ImportAll(ctx, records)
	if err != nil {
		return 0, fmt.Errorf("import legacy migration history: %w", err)
	}
	return imported, nil
}

// CopyMigrationHistory gives targetID the source's records, ids and order
// unchanged, owned by the copy. The target is a freshly allocated project, so
// whatever an earlier attempt left there is replaced rather than merged.
func (h *MigrationHistory) CopyMigrationHistory(ctx context.Context, sourceID, targetID string) error {
	for _, id := range []string{sourceID, targetID} {
		if _, err := security.SafePathComponent(id); err != nil {
			return fmt.Errorf("copy migration history: project id %q: %w", id, err)
		}
	}
	records, err := h.List(ctx, sourceID)
	if err != nil {
		return err
	}
	// A run belongs to the database it started on; the copy's reaper would settle it for a database that never ran it.
	records = slices.DeleteFunc(records, func(r domain.MigrationRecord) bool { return r.Status == migrationStatusRunning })
	// A transaction id means nothing in the copy's database: its unexplained runs stay unexplained.
	for i := range records {
		records[i].TransactionID, records[i].TransactionDatabase = "", ""
	}
	if err := h.table.ReplaceAll(ctx, targetID, records); err != nil {
		return fmt.Errorf("place migration history of %s: %w", targetID, err)
	}
	return nil
}

// Get is one record of a project, or nil.
func (h *MigrationHistory) Get(ctx context.Context, projectID, id string) (*domain.MigrationRecord, error) {
	record, err := h.table.Get(ctx, projectID, id)
	if err != nil {
		return nil, fmt.Errorf("read migration record %s: %w", id, err)
	}
	return record, nil
}

// Settle saves the final form of a RUNNING record; false means another settler was first.
func (h *MigrationHistory) Settle(ctx context.Context, record domain.MigrationRecord) (bool, error) {
	return h.table.Settle(ctx, record)
}

// SettleRead settles the record as it was read; false means it was settled or its transaction saved since.
func (h *MigrationHistory) SettleRead(ctx context.Context, record domain.MigrationRecord, readTransactionID string) (bool, error) {
	return h.table.SettleRead(ctx, record, readTransactionID)
}

// SaveTransaction keeps the transaction of a RUNNING record; false means it is no longer RUNNING.
func (h *MigrationHistory) SaveTransaction(ctx context.Context, projectID, id string, ref schema.TransactionRef) (bool, error) {
	return h.table.SaveTransaction(ctx, projectID, id, ref.ID, ref.Database)
}

// Resolve saves what the database said about a record whose outcome was unknown; false means another was first.
func (h *MigrationHistory) Resolve(ctx context.Context, record domain.MigrationRecord) (bool, error) {
	return h.table.Resolve(ctx, record)
}

// Heartbeat marks a RUNNING record alive; false means it is no longer RUNNING.
func (h *MigrationHistory) Heartbeat(ctx context.Context, projectID, id string, at time.Time) (bool, error) {
	return h.table.Heartbeat(ctx, projectID, id, at)
}

// ListRunning is every RUNNING record of every project.
func (h *MigrationHistory) ListRunning(ctx context.Context) ([]domain.MigrationRecord, error) {
	return h.table.ListRunning(ctx)
}
