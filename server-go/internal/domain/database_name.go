package domain

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
)

// Apps bind a database by the name it has inside its server, so the databases of one project are each
// named differently (EXC-1185).

// DefaultDatabaseName is what a database is named when nothing names it: a project's first.
const DefaultDatabaseName = "app"

// maxInternalDatabaseName is the longest database name every engine takes.
const maxInternalDatabaseName = 63

// reservedDatabaseNames are databases an engine or the platform makes itself, and the words pg_hba reads as
// something else than a database's name.
var reservedDatabaseNames = map[string]bool{
	"postgres": true, "template0": true, "template1": true,
	"all": true, "sameuser": true, "samerole": true, "samegroup": true, "replication": true,
	"mysql": true, "sys": true, "information_schema": true, "performance_schema": true, "auth": true, "excalibase": true,
	"admin": true, "local": true, "config": true,
}

var reservedDatabasePrefixes = []string{"pg_", "excalibase_"}

// ReservedDatabaseName says a database beside another may not be given this name.
func ReservedDatabaseName(name string) bool {
	return reservedDatabaseNames[name] ||
		slices.ContainsFunc(reservedDatabasePrefixes, func(prefix string) bool { return strings.HasPrefix(name, prefix) })
}

// DatabaseNameBesideOthers makes a database's name from its display name: lowercase letters, digits and
// underscores, not reserved, not the default and none of taken. A MySQL name has no underscore, see
// ErrMySQLDatabaseName.
func DatabaseNameBesideOthers(engine DatabaseType, display string, taken map[string]bool) string {
	between := "_"
	if engine == MySQL {
		between = ""
	}
	base := plainDatabaseName(display, between)
	name := base
	for n := 2; name == DefaultDatabaseName || taken[name] || ReservedDatabaseName(name); n++ {
		suffix := between + strconv.Itoa(n)
		name = base[:min(len(base), maxInternalDatabaseName-len(suffix))] + suffix
	}
	return name
}

func plainDatabaseName(display, between string) string {
	words := strings.FieldsFunc(strings.ToLower(display), func(r rune) bool {
		return (r < 'a' || r > 'z') && (r < '0' || r > '9')
	})
	name := strings.Join(words, between)
	switch {
	case name == "":
		return "db"
	case name[0] >= '0' && name[0] <= '9', ReservedDatabaseName(name) && !reservedDatabaseNames[name], name == "excalibase":
		name = "db" + between + name
	}
	return name[:min(len(name), maxInternalDatabaseName)]
}

// NameBesideOthers settles the database name of a database about to join others of its project, whose names
// these are. With no others the name stays as asked. A caller's own name another has is ErrDatabaseNameShared.
func (inst *DatabaseInstance) NameBesideOthers(others []string) error {
	if len(others) == 0 {
		return nil
	}
	taken := make(map[string]bool, len(others))
	for _, name := range others {
		taken[name] = true
	}
	if inst.DatabaseName == "" {
		inst.DatabaseName = DatabaseNameBesideOthers(inst.DBType, inst.ProjectName, taken)
		return nil
	}
	if taken[inst.DatabaseName] {
		return fmt.Errorf(wrapReasonFormat, ErrDatabaseNameShared, inst.DatabaseName)
	}
	return nil
}

// ErrDatabaseNameShared refuses a database name another database of the project already has.
var ErrDatabaseNameShared = errors.New("another database of this project already has that name")

// NamedDatabase is a database of a project and the name it has inside its server.
type NamedDatabase struct {
	ID           string
	DatabaseName string
}

// DatabaseReferenceName is what an app of appsDatabase writes to name database id among its project's
// databases, listed oldest first: the database's name where that says which one, else its id. A shared name
// says the oldest one only to the oldest one's own apps (service.AppDatabases.Find).
func DatabaseReferenceName(databases []NamedDatabase, id, appsDatabase string) string {
	at := slices.IndexFunc(databases, func(d NamedDatabase) bool { return d.ID == id })
	if at < 0 || databases[at].DatabaseName == "" {
		return ""
	}
	name := databases[at].DatabaseName
	shared := slices.ContainsFunc(databases, func(d NamedDatabase) bool { return d.ID != id && d.DatabaseName == name })
	if shared && (at != 0 || appsDatabase != id) {
		return id
	}
	return name
}
