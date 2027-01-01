package domain

import (
	"errors"
	"fmt"
	"slices"
	"time"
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

// ValidateReplicaSource checks a project can be streamed from: a running Postgres primary with a database,
// not a replica itself (a replica of a replica is refused). Whose it is, is the route's project gate.
func ValidateReplicaSource(source *DatabaseInstance) error {
	switch {
	case source == nil:
		return fmt.Errorf("%w: no such project", ErrReplicaSourceUnsuitable)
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

// ReplicasFirst orders databases so every read replica comes before any primary, keeping the order within
// each kind. A teardown walking a list in this order never meets a source whose replicas are still there.
func ReplicasFirst(instances []*DatabaseInstance) []*DatabaseInstance {
	ordered := slices.Clone(instances)
	slices.SortStableFunc(ordered, func(a, b *DatabaseInstance) int {
		switch {
		case a.IsReadReplica() == b.IsReadReplica():
			return 0
		case a.IsReadReplica():
			return -1
		default:
			return 1
		}
	})
	return ordered
}

// ReplicaLag is how far a read replica is behind its source (EXC-956), read on the replica itself. Bytes is the WAL
// the source has sent that the replica has not applied yet; Seconds is how long ago the replica applied the last
// change it holds, and is zero while Bytes is zero: a source with nothing to write ages that clock for no reason.
// On a replica that is not receiving (EXC-1604) Bytes is what the source wrote after the position the replica
// stands at, and State says whether it can still catch up. A number nobody measured is nil and left out of the
// answer, so that none reads as "caught up"; a receiving replica always has both, also when they are zero.
type ReplicaLag struct {
	Streaming bool         `json:"streaming"`
	Bytes     *int64       `json:"bytes,omitempty"`
	Seconds   *float64     `json:"seconds,omitempty"`
	State     ReplicaState `json:"state,omitempty"`
	// DataUntil is when the source made the last change the replica holds; nil while it receives, or not known.
	DataUntil *time.Time `json:"dataUntil,omitempty"`
}

// ReplicaState is whether a running replica gets its source's changes.
type ReplicaState string

const (
	ReplicaReceiving    ReplicaState = "receiving"
	ReplicaNotReceiving ReplicaState = "not_receiving"
	// ReplicaLost cannot catch up: its source no longer keeps the changes it needs.
	ReplicaLost ReplicaState = "lost"
	// ReplicaSourceStopped has a source that is paused.
	ReplicaSourceStopped ReplicaState = "source_stopped"
	// ReplicaUnknown receives nothing, and what it lacks could not be told.
	ReplicaUnknown ReplicaState = "unknown"
)

// DependantsFirst orders a teardown of many databases so nothing is refused for what still depends on it:
// read replicas before their sources, then every database before the one in its project's own namespace
// (holdsApps), which is refused while a database added to it later remains (EXC-946), then the newest
// first. A row with no creation time goes last of its group. holdsApps may be nil: none holds it.
func DependantsFirst(instances []*DatabaseInstance, holdsApps func(*DatabaseInstance) bool) []*DatabaseInstance {
	holds := func(inst *DatabaseInstance) bool { return holdsApps != nil && holdsApps(inst) }
	ordered := slices.Clone(instances)
	slices.SortStableFunc(ordered, func(a, b *DatabaseInstance) int {
		switch {
		case a.IsReadReplica() != b.IsReadReplica():
			return boolOrder(a.IsReadReplica())
		case holds(a) != holds(b):
			return -boolOrder(holds(a))
		default:
			return createdOf(b).Compare(createdOf(a))
		}
	})
	return ordered
}

// boolOrder sorts true first.
func boolOrder(first bool) int {
	if first {
		return -1
	}
	return 1
}

func createdOf(inst *DatabaseInstance) time.Time {
	if inst.CreatedAt == nil {
		return time.Time{}
	}
	return inst.CreatedAt.Time
}
