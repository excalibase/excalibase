package provisioner

import "testing"

// The DocumentDB superuser is a Mongo login, so its password must never read
// as a command-line option.
func TestDocumentDBSuperuserPasswordNeverStartsWithDash(t *testing.T) {
	for i := 0; i < 20000; i++ {
		password := documentDBSuperuserPassword()
		if password == "" || password[0] == '-' || password[0] == '_' {
			t.Fatalf("password %q must not start with - or _", password)
		}
	}
}
