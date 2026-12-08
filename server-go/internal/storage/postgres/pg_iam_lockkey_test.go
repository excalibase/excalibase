package postgres

import (
	"fmt"
	"os"
	"strings"
	"testing"
)

// The store and the trigger of 000178 take one advisory lock; they only exclude each other if the key
// space and the name they hash are the same.
func TestPersonLockKeyIsTheOneTheMigrationTakes(t *testing.T) {
	up, err := os.ReadFile("migrations/000178_iam_row_move_marker.up.sql")
	if err != nil {
		t.Fatal(err)
	}
	want := fmt.Sprintf("pg_advisory_xact_lock(%d, hashtext(NEW.org_id || '/' || NEW.user_id))", iamPersonLockSpace)
	if !strings.Contains(string(up), want) {
		t.Fatalf("000178 does not contain %q", want)
	}
	if !strings.Contains(lockPersonSQL, "pg_advisory_xact_lock($1, hashtext($2))") {
		t.Fatalf("the store's lock is %q", lockPersonSQL)
	}
}
