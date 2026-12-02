package domain

import (
	"encoding/json"
	"slices"
	"strings"
)

// The vault record the engine reads for a DocumentDB project (EXC-930). It is
// the engine's own contract: engine, host, port, database, username, password,
// tls, sslrootcert and collections. The engine refuses a document record that
// carries rules (permissions, policies, columnPolicies, openCollections) or its
// own uri, so none is ever written here.
const (
	// CredentialEngineDocumentDB is the engine value of a DocumentDB project's record.
	CredentialEngineDocumentDB = "documentdb"
	// CredentialCollectionsKey holds the declared collections as JSON array text.
	CredentialCollectionsKey = "collections"
	// DocumentRecordCredential is the vault credential the record is filed
	// under, beside the project's Postgres logins. It is not excalibase_app:
	// the platform's own readers still open the Postgres database with that.
	DocumentRecordCredential = "excalibase_document"
	// DocumentEngineLogin is the Mongo login the engine uses in that record.
	// The "excalibase" prefix is reserved, so no customer can create or delete it.
	DocumentEngineLogin = "excalibase_engine"
	// NoCollections is the declared-collections text of a record nobody has declared for yet.
	NoCollections = "[]"
)

// The keys of a document record that the platform also reads back.
const (
	recordHost     = "host"
	recordPort     = "port"
	recordDatabase = "database"
	recordUsername = "username"
	recordPassword = "password"
)

// documentRecordKeys are the only keys the engine's contract allows in a document record.
var documentRecordKeys = []string{CredentialEngineKey, recordHost, recordPort, recordDatabase, recordUsername, recordPassword, CredentialTLSKey, CredentialServerCAKey, CredentialCollectionsKey}

// DocumentRecordServable reports whether a filed record may be handed to the
// engine: a complete document record whose collections are declared. The engine
// refuses a record without collections, so one without them stays unserved and
// the engine keeps reading the project's Postgres record.
func DocumentRecordServable(record map[string]string) bool {
	for key := range record {
		if !slices.Contains(documentRecordKeys, key) {
			return false
		}
	}
	if record[CredentialEngineKey] != CredentialEngineDocumentDB || record[CredentialTLSKey] != CredentialTLSRequired {
		return false
	}
	for _, key := range []string{recordHost, recordPort, recordDatabase, recordUsername, recordPassword, CredentialServerCAKey} {
		if strings.TrimSpace(record[key]) == "" {
			return false
		}
	}
	return HasDeclaredCollections(record[CredentialCollectionsKey])
}

// HasDeclaredCollections is true for JSON array text holding at least one collection.
func HasDeclaredCollections(collections string) bool {
	var declared []json.RawMessage
	return json.Unmarshal([]byte(collections), &declared) == nil && len(declared) > 0
}
