package config

import (
	_ "embed"
	"strings"

	"github.com/excalibase/provisioning-poc/internal/natsauth"
)

// Realtime on a DocumentDB project (EXC-929). DocumentDB serves no change
// streams, so a watcher in its documentdb mode decodes the cluster's data
// tables from logical replication. What that needs of the database is in
// documentdb_realtime.sql, run as the superuser by both deployment modes.

//go:embed documentdb_realtime.sql
var documentDBRealtimeScript string

// DocumentDBWatcherPublication is the publication the document watcher reads:
// every table in documentdb_data and the catalog of collection names.
const DocumentDBWatcherPublication = "documentdb_watcher_pub"

// DocumentDBWatcherSlot is the document watcher's replication slot. It
// matches the watcher's default cleanup pattern (^cdc_) like the row
// watcher's own, and lives in another database, so neither drops the other's.
const DocumentDBWatcherSlot = natsauth.NamesSlot

// DocumentDBSlotOwnersTable is the watcher's slot owner registry in the
// DocumentDB database, schema-qualified so no search_path decides it.
const DocumentDBSlotOwnersTable = "excalibase_cdc.excalibase_cdc_slot_owners"

// DocumentDBWatcherNamesBucket is the JetStream bucket the document watcher
// keeps its collection id to name map in.
const DocumentDBWatcherNamesBucket = natsauth.NamesBucket

// DocumentDBRealtimeSQL returns the file's statements in order, without their
// terminators, so each can be a CNPG postInitSQL entry or one psql script line.
func DocumentDBRealtimeSQL() []string {
	return splitSQLStatements(documentDBRealtimeScript)
}

// DocumentDBRealtimePublicationCheckSQL answers t when the project's realtime
// was set up: the publication exists and the superuser owns it.
const DocumentDBRealtimePublicationCheckSQL = "SELECT EXISTS (SELECT 1 FROM pg_catalog.pg_publication p " +
	"JOIN pg_catalog.pg_roles r ON r.oid = p.pubowner WHERE p.pubname = '" + DocumentDBWatcherPublication + "' AND r.rolsuper)"

// Setting is one postgres server setting.
type Setting struct {
	Name  string
	Value string
}

// documentDBRealtimeSettings decode logically with room for the row watcher's
// slot, the document watcher's and a standby's. They are CloudNativePG's own
// defaults, stated so a single host runs what Kubernetes runs; the WAL a
// stalled slot may hold is capped per tier as for every project.
var documentDBRealtimeSettings = []Setting{
	{Name: "wal_level", Value: "logical"},
	{Name: "max_replication_slots", Value: "32"},
}

// DocumentDBRealtimeSettings returns a copy callers may change.
func DocumentDBRealtimeSettings() []Setting {
	return append([]Setting(nil), documentDBRealtimeSettings...)
}

// splitSQLStatements cuts a script at the semicolons that end statements:
// not inside quotes, dollar-quoted bodies or comments. Comments are dropped.
func splitSQLStatements(script string) []string {
	var statements []string
	var current strings.Builder
	flush := func() {
		if statement := strings.TrimSpace(current.String()); statement != "" {
			statements = append(statements, statement)
		}
		current.Reset()
	}
	for i := 0; i < len(script); {
		switch {
		case strings.HasPrefix(script[i:], "--"):
			i += lineCommentLength(script[i:])
		case script[i] == '\'':
			n := quotedLength(script[i:])
			current.WriteString(script[i : i+n])
			i += n
		case script[i] == '$':
			n := dollarQuotedLength(script[i:])
			current.WriteString(script[i : i+n])
			i += n
		case script[i] == ';':
			flush()
			i++
		default:
			current.WriteByte(script[i])
			i++
		}
	}
	flush()
	return statements
}

func lineCommentLength(text string) int {
	if end := strings.IndexByte(text, '\n'); end >= 0 {
		return end
	}
	return len(text)
}

// quotedLength spans a single-quoted literal; a doubled quote is an escaped one.
func quotedLength(text string) int {
	for i := 1; i < len(text); i++ {
		if text[i] != '\'' {
			continue
		}
		if i+1 < len(text) && text[i+1] == '\'' {
			i++
			continue
		}
		return i + 1
	}
	return len(text)
}

// dollarQuotedLength spans $tag$ ... $tag$, or a lone $ that opens nothing.
func dollarQuotedLength(text string) int {
	end := strings.IndexByte(text[1:], '$')
	if end < 0 {
		return 1
	}
	tag := text[:end+2]
	for _, r := range tag[1 : len(tag)-1] {
		if r != '_' && (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (r < '0' || r > '9') {
			return 1
		}
	}
	closing := strings.Index(text[len(tag):], tag)
	if closing < 0 {
		return len(text)
	}
	return len(tag) + closing + len(tag)
}
