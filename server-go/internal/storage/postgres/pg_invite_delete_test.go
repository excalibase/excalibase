//go:build integration

package postgres

import (
	"context"
	"errors"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/storage"
)

// deleteInvite proves only the invite's own org removes it, then removes it.
func deleteInvite(t *testing.T, store *Store, orgID string, id int64) {
	t.Helper()
	if err := store.DeletePendingInvite(context.Background(), "another-org", id); !errors.Is(err, storage.ErrInviteInvalid) {
		t.Errorf("another org's id removes nothing, got %v", err)
	}
	if err := store.DeletePendingInvite(context.Background(), orgID, id); err != nil {
		t.Fatal(err)
	}
}
