//go:build integration

package projectdb

import (
	"context"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// Another replica rotates a project's password and files it in the vault. This
// replica's pooled login still holds the old one: the next new connection must
// be refused once, reread the vault and succeed, with no pool reopened.
func TestIntegration_APooledLoginSurvivesACredentialRotatedByAnotherReplica(t *testing.T) {
	host, port := startPlainPostgres(t)
	creds := map[string]string{"host": host, "port": port, "username": "excalibase_app", "password": "app-pw", "database": "app"}
	vault := fakeVault{data: map[string]map[string]string{"projects/proj_rot/credentials/excalibase_app": creds}}
	o := NewOpener(testStore(t, &domain.DatabaseInstance{ProjectID: "proj_rot", Status: "ACTIVE"}), vault,
		Overrides{Host: host, Port: port, SSLMode: "disable"}, PoolLimits{})
	t.Cleanup(o.Close)
	ctx := context.Background()
	db, err := o.Open(ctx, "proj_rot")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.PingContext(ctx); err != nil {
		t.Fatalf("before the rotation: %v", err)
	}

	rotator, err := OpenPostgres("host="+host+" port="+port+" user=excalibase_app password=app-pw dbname=app sslmode=disable", ProbeIOTimeout)
	if err != nil {
		t.Fatal(err)
	}
	defer rotator.Close()
	if _, err := rotator.ExecContext(ctx, `ALTER ROLE excalibase_app PASSWORD 'rotated-pw'`); err != nil {
		t.Fatal(err)
	}
	vault.data["projects/proj_rot/credentials/excalibase_app"] = map[string]string{
		"host": host, "port": port, "username": "excalibase_app", "password": "rotated-pw", "database": "app"}

	db.SetMaxIdleConns(0) // drop the warm connection, as a lifetime or idle recycle does
	if err := db.PingContext(ctx); err != nil {
		t.Fatalf("after the rotation: %v, want the pool to reread the vault and log in", err)
	}
	db.SetMaxIdleConns(0)
	if err := db.PingContext(ctx); err != nil {
		t.Fatalf("second new connection: %v", err)
	}
}

// The owner pool rereads the owner's record, not the app role's: only the
// owner's record carries the rotated password here.
func TestIntegration_AnOwnerPoolRereadsTheOwnersCredentialAfterARotation(t *testing.T) {
	host, port := startPlainPostgres(t)
	ownerPath := "projects/proj_own/credentials/admin"
	vault := fakeVault{data: map[string]map[string]string{ownerPath: {
		"host": host, "port": port, "username": "excalibase_app", "password": "app-pw", "database": "app"}}}
	o := NewOpener(testStore(t, &domain.DatabaseInstance{ProjectID: "proj_own", Status: "ACTIVE"}), vault,
		Overrides{Host: host, Port: port, SSLMode: "disable"}, PoolLimits{})
	t.Cleanup(o.Close)
	ctx := context.Background()
	db, err := o.OpenOwner(ctx, "proj_own")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.PingContext(ctx); err != nil {
		t.Fatalf("before the rotation: %v", err)
	}
	rotator, err := OpenPostgres("host="+host+" port="+port+" user=excalibase_app password=app-pw dbname=app sslmode=disable", ProbeIOTimeout)
	if err != nil {
		t.Fatal(err)
	}
	defer rotator.Close()
	if _, err := rotator.ExecContext(ctx, `ALTER ROLE excalibase_app PASSWORD 'rotated-pw'`); err != nil {
		t.Fatal(err)
	}
	vault.data[ownerPath] = map[string]string{"host": host, "port": port, "username": "excalibase_app", "password": "rotated-pw", "database": "app"}
	db.SetMaxIdleConns(0)
	if err := db.PingContext(ctx); err != nil {
		t.Fatalf("after the rotation: %v, want the owner pool to reread the owner's record", err)
	}
}
