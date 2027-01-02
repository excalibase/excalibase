package service

import (
	"context"
	"fmt"
	"strings"
	"testing"
)

// A Mongo password reaches mongosh, drivers and copy-paste commands; one that
// starts with "-" or "_" reads as an option there.
func TestGenerateMongoPasswordNeverStartsWithDashOrUnderscore(t *testing.T) {
	for i := 0; i < 20000; i++ {
		password := generateMongoPassword(mongoUserPasswordLength)
		if len(password) != mongoUserPasswordLength {
			t.Fatalf("length %d, want %d", len(password), mongoUserPasswordLength)
		}
		if strings.ContainsRune("-_", rune(password[0])) {
			t.Fatalf("password %q starts with %q", password, password[0])
		}
	}
}

func TestGenerateMongoPasswordFirstCharIsAlphanumericAndVaries(t *testing.T) {
	seen := map[byte]bool{}
	for i := 0; i < 5000; i++ {
		first := generateMongoPassword(mongoUserPasswordLength)[0]
		if !strings.ContainsRune(mongoFirstCharAlphabet, rune(first)) {
			t.Fatalf("first char %q outside the alphabet", first)
		}
		seen[first] = true
	}
	if len(seen) < 55 {
		t.Fatalf("first char took only %d values; want it spread over the alphabet", len(seen))
	}
}

// stubMongoPasswords makes every Mongo password "sentinel-N" in call order.
func stubMongoPasswords(t *testing.T) {
	t.Helper()
	original := newMongoPassword
	calls := 0
	newMongoPassword = func() string {
		calls++
		return fmt.Sprintf("sentinel-%d", calls)
	}
	t.Cleanup(func() { newMongoPassword = original })
}

func TestCreateMongoUserTakesItsPasswordFromTheMongoGenerator(t *testing.T) {
	stubMongoPasswords(t)
	h := newMongoUsersHarness(t)
	cred, err := h.svc.CreateMongoUser(context.Background(), mongoProject, "reporting", MongoRoleRead)
	if err != nil {
		t.Fatalf("CreateMongoUser: %v", err)
	}
	if cred.Password != "sentinel-1" || h.vault.at("projects/" + mongoProject + "/mongo-users/reporting")["password"] != "sentinel-1" {
		t.Errorf("password = %q", cred.Password)
	}
}

func TestRotateMongoUserTakesItsPasswordFromTheMongoGenerator(t *testing.T) {
	stubMongoPasswords(t)
	h := newMongoUsersHarness(t)
	ctx := context.Background()
	if _, err := h.svc.CreateMongoUser(ctx, mongoProject, "reporting", MongoRoleRead); err != nil {
		t.Fatal(err)
	}
	rotated, err := h.svc.RotateMongoUser(ctx, mongoProject, "reporting")
	if err != nil {
		t.Fatalf("RotateMongoUser: %v", err)
	}
	if rotated.Password != "sentinel-2" || h.vault.at("projects/" + mongoProject + "/mongo-users/reporting")["password"] != "sentinel-2" {
		t.Errorf("password = %q", rotated.Password)
	}
}

func TestDocBrowserLoginTakesItsPasswordFromTheMongoGenerator(t *testing.T) {
	stubMongoPasswords(t)
	h := newDocBrowserHarness(t)
	if err := h.enable(t); err != nil {
		t.Fatalf("enableDocumentDB: %v", err)
	}
	if got := mustPassword(t, h, docBrowserVaultPath(documentDBProject().ProjectID)); got != "sentinel-1" {
		t.Errorf("password = %q", got)
	}
}

func TestEngineRecordTakesItsPasswordFromTheMongoGenerator(t *testing.T) {
	stubMongoPasswords(t)
	h := newDocBrowserHarness(t).withEngine()
	if err := h.enable(t); err != nil {
		t.Fatalf("enableDocumentDB: %v", err)
	}
	record, err := h.engineRecord()
	if err != nil {
		t.Fatalf("no record: %v", err)
	}
	if !strings.HasPrefix(record["password"], "sentinel-") {
		t.Errorf("password = %q", record["password"])
	}
}
