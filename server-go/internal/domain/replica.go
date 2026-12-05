package domain

import (
	"errors"
	"fmt"
)

// DatabaseKind says whether a database is a normal project or a read replica of another (EXC-956).
type DatabaseKind string

const (
	KindPrimary     DatabaseKind = "PRIMARY"
	KindReadReplica DatabaseKind = "READ_REPLICA"
)

// KindOrDefault is the row's kind; a row an older server wrote has none and is a primary.
func (inst *DatabaseInstance) KindOrDefault() DatabaseKind {
	if inst.Kind == "" {
		return KindPrimary
	}
	return inst.Kind
}

// IsReadReplica reports whether the database streams from a source project and refuses writes.
func (inst *DatabaseInstance) IsReadReplica() bool {
	return inst.KindOrDefault() == KindReadReplica
}

// ValidateReplicaKind refuses a kind the server does not know and a kind that disagrees
// with its source: a replica names its source, a primary names none.
func ValidateReplicaKind(inst *DatabaseInstance) error {
	switch inst.KindOrDefault() {
	case KindReadReplica:
		if inst.SourceProjectID == "" {
			return errors.New("a read replica must name the project it streams from")
		}
		if inst.SourceProjectID == inst.ProjectID {
			return errors.New("a read replica cannot stream from itself")
		}
	case KindPrimary:
		if inst.SourceProjectID != "" {
			return errors.New("a primary database cannot name a source project")
		}
	default:
		return fmt.Errorf("unknown database kind %q", inst.Kind)
	}
	return nil
}

// ErrReplicaSourceUnsuitable is a source project a replica cannot stream from; the message names why.
var ErrReplicaSourceUnsuitable = errors.New("this database cannot have a read replica")

// ValidateReplicaSource checks a project can be streamed from on behalf of an org: it is the org's own, a
// running Postgres primary with a database, and not a replica itself (a replica of a replica is refused).
func ValidateReplicaSource(source *DatabaseInstance, orgID string) error {
	switch {
	case source == nil:
		return fmt.Errorf("%w: no such project", ErrReplicaSourceUnsuitable)
	case source.OrgID != orgID:
		return fmt.Errorf("%w: it belongs to another organisation", ErrReplicaSourceUnsuitable)
	case source.IsReadReplica():
		return fmt.Errorf("%w: it is itself a read replica", ErrReplicaSourceUnsuitable)
	case source.NoDatabase:
		return fmt.Errorf("%w: the project has no database", ErrReplicaSourceUnsuitable)
	case source.DBType != PostgreSQL:
		return fmt.Errorf("%w: only PostgreSQL databases have read replicas", ErrReplicaSourceUnsuitable)
	case source.Status != string(StatusActive):
		return fmt.Errorf("%w: the database is %s, not running", ErrReplicaSourceUnsuitable, source.Status)
	}
	return nil
}
