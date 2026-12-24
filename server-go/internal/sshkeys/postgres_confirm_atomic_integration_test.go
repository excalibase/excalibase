//go:build integration

package sshkeys_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/credgen"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/sshkeys"
	"github.com/excalibase/provisioning-poc/internal/testutil/pgstore"
)

// A key that could not be saved leaves its mailed link usable; once it is saved
// the link is spent.
func TestPending_ALinkWhoseKeyCouldNotBeSavedStillWorks(t *testing.T) {
	platform := pgstore.New(t)
	ctx := credgen.Unchecked(context.Background())
	seedUser(t, platform, "atomic-a")
	store := sshkeys.NewPostgresStore(platform.DB(), domain.DefaultSSHKeyLimits())
	service := sshkeys.NewService(store)

	const token = "the-mailed-link"
	sum := sha256.Sum256([]byte(token))
	record := pendingRecord(t, "atomic-a", 7)
	record.Hash = hex.EncodeToString(sum[:])
	record.CreatedAt, record.ConfirmBy = time.Now().UTC(), time.Now().UTC().Add(domain.SSHKeyConfirmTTL)
	if err := store.StorePending(ctx, record); err != nil {
		t.Fatal(err)
	}
	exec := func(sql string) {
		if _, err := platform.DB().ExecContext(context.Background(), sql); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	exec(`CREATE FUNCTION refuse() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'refused'; END $$`)
	exec(`CREATE TRIGGER refuse BEFORE INSERT ON ssh_keys FOR EACH ROW EXECUTE FUNCTION refuse()`)

	if _, err := service.Confirm(ctx, "atomic-a", token); err == nil || errors.Is(err, sshkeys.ErrCannotAdd) {
		t.Fatalf("saving the key should have failed: %v", err)
	}
	exec(`DROP FUNCTION refuse() CASCADE`)

	key, err := service.Confirm(ctx, "atomic-a", token)
	if err != nil || key.ID != record.Key.ID {
		t.Fatalf("the same link afterwards: %+v, %v", key, err)
	}
	if _, err := service.Confirm(ctx, "atomic-a", token); !errors.Is(err, sshkeys.ErrCannotAdd) {
		t.Fatalf("a second use: %v", err)
	}
}
