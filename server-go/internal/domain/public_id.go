package domain

import "strings"

const (
	canonicalDatabasePrefix = "db-"
	legacyDatabasePrefix    = "proj-"
)

// PublicID is the canonical id a database shows: db- followed by the suffix of a
// legacy proj- key, or the key itself when it already starts with db-. It matches
// what the database_aliases migration stores. An empty key is a bug, not a database.
func PublicID(key string) string {
	switch {
	case key == "":
		panic("domain: public id of an empty database key")
	case strings.HasPrefix(key, canonicalDatabasePrefix):
		return key
	case strings.HasPrefix(key, legacyDatabasePrefix):
		return canonicalDatabasePrefix + strings.TrimPrefix(key, legacyDatabasePrefix)
	}
	return canonicalDatabasePrefix + key
}

// IsCanonicalDatabaseID reports whether id is spelled as a public database id.
func IsCanonicalDatabaseID(id string) bool {
	return strings.HasPrefix(id, canonicalDatabasePrefix) && len(id) > len(canonicalDatabasePrefix)
}
