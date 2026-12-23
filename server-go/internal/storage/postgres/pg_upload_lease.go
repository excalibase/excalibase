package postgres

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"time"

	"github.com/excalibase/provisioning-poc/internal/storagesvc"
)

var _ storagesvc.UploadLeases = (*Store)(nil)

// uploadLeaseKey keeps the row small: an upload's id carries the store's own long id.
func uploadLeaseKey(upload string) string {
	sum := sha256.Sum256([]byte(upload))
	return hex.EncodeToString(sum[:])
}

// AcquireUploadLease takes the upload's lease unless another holder's is still
// running. The database's clock decides, so replicas cannot disagree. Rows a
// stopped replica left behind are cleared on the way.
func (s *Store) AcquireUploadLease(ctx context.Context, key, holder string, ttl time.Duration) (bool, error) {
	if _, err := s.db.ExecContext(ctx,
		`DELETE FROM storage_upload_leases WHERE expires_at < now() - interval '1 hour'`); err != nil {
		return false, fmt.Errorf("clear lapsed upload leases: %w", err)
	}
	return s.uploadLeaseRow(ctx, "acquire", `
		INSERT INTO storage_upload_leases (upload_key, holder, expires_at)
		VALUES ($1, $2, now() + make_interval(secs => $3))
		ON CONFLICT (upload_key) DO UPDATE SET holder = EXCLUDED.holder, expires_at = EXCLUDED.expires_at
		WHERE storage_upload_leases.expires_at < now() OR storage_upload_leases.holder = EXCLUDED.holder`,
		uploadLeaseKey(key), holder, ttl.Seconds())
}

// RenewUploadLease extends the holder's lease; false means another holder has it or it is gone.
func (s *Store) RenewUploadLease(ctx context.Context, key, holder string, ttl time.Duration) (bool, error) {
	return s.uploadLeaseRow(ctx, "renew",
		`UPDATE storage_upload_leases SET expires_at = now() + make_interval(secs => $3) WHERE upload_key = $1 AND holder = $2`,
		uploadLeaseKey(key), holder, ttl.Seconds())
}

// ReleaseUploadLease gives the lease back, if it is still the holder's.
func (s *Store) ReleaseUploadLease(ctx context.Context, key, holder string) error {
	_, err := s.uploadLeaseRow(ctx, "release",
		`DELETE FROM storage_upload_leases WHERE upload_key = $1 AND holder = $2`, uploadLeaseKey(key), holder)
	return err
}

// uploadLeaseRow runs one statement on a lease and says whether it touched the row.
func (s *Store) uploadLeaseRow(ctx context.Context, action, statement string, args ...any) (bool, error) {
	result, err := s.db.ExecContext(ctx, statement, args...)
	if err != nil {
		return false, fmt.Errorf("%s upload lease: %w", action, err)
	}
	rows, err := result.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("%s upload lease: %w", action, err)
	}
	return rows == 1, nil
}
