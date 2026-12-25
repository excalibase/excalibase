package postgres

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

const (
	projectRevokedKeysSQL = `SELECT key_id, revoked_at FROM revoked_api_keys WHERE project_id = $1`
	// The audit log holds the revokes made before the list was kept.
	auditedSDKKeysSQL = `SELECT action, details, timestamp FROM audit_log WHERE resource = 'sdk_key' AND resource_id = $1 AND action IN ('sdk_key.create', 'sdk_key.revoke')`
	highestMadeKeySQL = `SELECT COALESCE(MAX(key_id), 0) FROM sdk_keys_made WHERE project_id = $1`
)

// keyRecord gathers what the platform knows of one project's API keys.
type keyRecord struct {
	revokedAt map[int64]time.Time
	highest   int64
}

func (k *keyRecord) seen(keyID int64) { k.highest = max(k.highest, keyID) }

func (k *keyRecord) revoked(keyID int64, at time.Time) {
	k.seen(keyID)
	if at.After(k.revokedAt[keyID]) {
		k.revokedAt[keyID] = at.UTC()
	}
}

// APIKeyRevocations is every revoke on record for a project, one per key with
// its latest time, and the highest key number seen there (EXC-1292).
func (s *Store) APIKeyRevocations(ctx context.Context, projectID string) ([]domain.RevokedAPIKey, int64, error) {
	record := &keyRecord{revokedAt: map[int64]time.Time{}}
	if err := s.readListedKeys(ctx, projectID, record); err != nil {
		return nil, 0, fmt.Errorf("read the revoked list: %w", err)
	}
	if err := s.readAuditedKeys(ctx, projectID, record); err != nil {
		return nil, 0, fmt.Errorf("read the audited keys: %w", err)
	}
	var made int64
	if err := s.db.QueryRowContext(ctx, highestMadeKeySQL, projectID).Scan(&made); err != nil {
		return nil, 0, fmt.Errorf("read the keys made: %w", err)
	}
	record.seen(made)
	rows := make([]domain.RevokedAPIKey, 0, len(record.revokedAt))
	for keyID, at := range record.revokedAt {
		rows = append(rows, domain.RevokedAPIKey{ProjectID: projectID, KeyID: keyID, RevokedAt: at})
	}
	slices.SortFunc(rows, func(a, b domain.RevokedAPIKey) int { return cmp.Compare(a.KeyID, b.KeyID) })
	return rows, record.highest, nil
}

func (s *Store) readListedKeys(ctx context.Context, projectID string, record *keyRecord) error {
	rows, err := s.db.QueryContext(ctx, projectRevokedKeysSQL, projectID)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var keyID int64
		var at time.Time
		if err := rows.Scan(&keyID, &at); err != nil {
			return err
		}
		record.revoked(keyID, at)
	}
	return rows.Err()
}

func (s *Store) readAuditedKeys(ctx context.Context, projectID string, record *keyRecord) error {
	rows, err := s.db.QueryContext(ctx, auditedSDKKeysSQL, projectID)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var action, details string
		var at time.Time
		if err := rows.Scan(&action, &details, &at); err != nil {
			return err
		}
		var entry struct {
			KeyID int64 `json:"keyId"`
		}
		// An entry that cannot be read stops the restore: it may be a revoke.
		if err := json.Unmarshal([]byte(details), &entry); err != nil || entry.KeyID <= 0 {
			return fmt.Errorf("an %s entry names no key", action)
		}
		if action == "sdk_key.revoke" {
			record.revoked(entry.KeyID, at)
		} else {
			record.seen(entry.KeyID)
		}
	}
	return rows.Err()
}
