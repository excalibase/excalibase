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
	found, _, err := l.read(projectID, func(name string, cause error) {
		log.Printf("WARN: migration record %s/%s is unreadable and is not listed: %v", projectID, name, cause)
	})
	return found, err
}

// badLegacyFile is a file that holds no record: empty, truncated, or not JSON.
type badLegacyFile struct{ project, name string }

// allRecords reads every project's readable files, and lists the ones it cannot parse.
func (l legacyMigrationFiles) allRecords() ([]domain.MigrationRecord, []badLegacyFile, error) {
	entries, err := os.ReadDir(filepath.Join(l.root, "projects"))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, fmt.Errorf("read legacy migration history: %w", err)
	}
	var all []domain.MigrationRecord
	var bad []badLegacyFile
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		found, names, err := l.read(entry.Name(), func(string, error) {
			// read lists the file; the caller decides what to do with it
		})
		if err != nil {
			return nil, nil, err
		}
		all = append(all, found...)
		for _, name := range names {
			bad = append(bad, badLegacyFile{project: entry.Name(), name: name})
		}
	}
	return all, bad, nil
}

// quarantine moves a file out of the history directory so it is neither read nor reported again.
func (l legacyMigrationFiles) quarantine(file badLegacyFile) error {
	target := filepath.Join(l.root, "quarantine", "migrations", file.project)
	if err := os.MkdirAll(target, 0o700); err != nil {
		return err
	}
	return os.Rename(filepath.Join(l.dir(file.project), file.name), filepath.Join(target, file.name))
}

// read parses a project's files in name order, and returns the names of the ones it could not parse.
func (l legacyMigrationFiles) read(projectID string, onBad func(name string, cause error)) ([]domain.MigrationRecord, []string, error) {
	dir := l.dir(projectID)
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, fmt.Errorf("read migration history of %s: %w", projectID, err)
	}
	records := make([]domain.MigrationRecord, 0, len(entries))
	var bad []string
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || filepath.Ext(name) != ".json" {
			continue
		}
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			return nil, nil, fmt.Errorf("read migration record %s/%s: %w", projectID, name, err)
		}
		var record domain.MigrationRecord
		if err := json.Unmarshal(data, &record); err != nil {
			onBad(name, err)
			bad = append(bad, name)
			continue
		}
		record.ID = strings.TrimSuffix(name, ".json")
		record.ProjectID = projectID
		records = append(records, record)
	}
	return records, bad, nil
}
