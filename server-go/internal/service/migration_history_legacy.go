package service

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"strings"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// legacyMigrationFiles reads the history an earlier release kept as one JSON
// file per migration under <root>/projects/<id>/migrations. Nothing writes
// there any more; it is read for one release and then goes.
type legacyMigrationFiles struct{ root string }

func (l legacyMigrationFiles) dir(projectID string) string {
	return filepath.Join(l.root, "projects", projectID, "migrations")
}

// records lists a project's readable files. A file ListMigrations cannot read was never listed, so it is skipped with a warning.
func (l legacyMigrationFiles) records(projectID string) ([]domain.MigrationRecord, error) {
	found, err := l.read(projectID, func(name string, cause error) error {
		log.Printf("WARN: migration record %s/%s is unreadable and is not listed: %v", projectID, name, cause)
		return nil
	})
	return found, err
}

// allRecords reads every project's files, and fails on the first one it cannot parse.
func (l legacyMigrationFiles) allRecords() ([]domain.MigrationRecord, error) {
	entries, err := os.ReadDir(filepath.Join(l.root, "projects"))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read legacy migration history: %w", err)
	}
	var all []domain.MigrationRecord
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		found, err := l.read(entry.Name(), func(name string, cause error) error {
			return fmt.Errorf("legacy migration record %s/%s is unreadable (fix or remove the file): %w", entry.Name(), name, cause)
		})
		if err != nil {
			return nil, err
		}
		all = append(all, found...)
	}
	return all, nil
}

// read parses a project's files in name order. onBad decides what an unparsable file means.
func (l legacyMigrationFiles) read(projectID string, onBad func(name string, cause error) error) ([]domain.MigrationRecord, error) {
	dir := l.dir(projectID)
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read migration history of %s: %w", projectID, err)
	}
	records := make([]domain.MigrationRecord, 0, len(entries))
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || filepath.Ext(name) != ".json" {
			continue
		}
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			return nil, fmt.Errorf("read migration record %s/%s: %w", projectID, name, err)
		}
		var record domain.MigrationRecord
		if err := json.Unmarshal(data, &record); err != nil {
			if stop := onBad(name, err); stop != nil {
				return nil, stop
			}
			continue
		}
		record.ID = strings.TrimSuffix(name, ".json")
		record.ProjectID = projectID
		records = append(records, record)
	}
	return records, nil
}
