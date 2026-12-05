package domain

import "testing"

func TestPublicIDOfAKeyIsItsDbSpelling(t *testing.T) {
	cases := map[string]string{
		"proj-abc123": "db-abc123",
		"db-abc123":   "db-abc123",
		"legacy":      "db-legacy",
	}
	for key, want := range cases {
		if got := PublicID(key); got != want {
			t.Errorf("PublicID(%q) = %q, want %q", key, got, want)
		}
	}
}

func TestPublicIDRefusesAnEmptyKey(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Error("PublicID of an empty key must panic, not return db-")
		}
	}()
	PublicID("")
}

func TestIsCanonicalDatabaseID(t *testing.T) {
	for id, want := range map[string]bool{"db-abc": true, "proj-abc": false, "prj-abc": false, "": false, "db-": false} {
		if got := IsCanonicalDatabaseID(id); got != want {
			t.Errorf("IsCanonicalDatabaseID(%q) = %v, want %v", id, got, want)
		}
	}
}
