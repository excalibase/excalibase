package domain

// PolicyChangeEvent is the NATS payload published on
// "policies.{projectId}.changed" after every successful policy write.
// Lives in domain so both the handler (producer) and the publisher
// (consumer of the type) can reference it without an import cycle.
type PolicyChangeEvent struct {
	ProjectID string `json:"projectId"`
	Kind      string `json:"kind"`     // "permission" | "function" | "project" | "credential" | "schema" | "suspension"
	Resource  string `json:"resource"` // what the change targets: a table, or a role for a credential change
	PolicyID  string `json:"policyId"`
	Op        string `json:"op"` // OpChangeCreate | OpChangeUpdate | OpChangeDelete
}

// The operations a PolicyChangeEvent carries. Consumers switch on these, so
// the set is closed: a change that replaces something that already exists —
// a rotated credential included — is an update, not a verb of its own.
const (
	OpChangeCreate = "create"
	OpChangeUpdate = "update"
	OpChangeDelete = "delete"
)

// CredentialChangeKind is the Kind carried on PolicyChangeEvent when a
// project's role passwords are rotated. The engine and the auth service cache
// the credentials they read from vault with a TTL, so without this event they
// keep a password the database has already stopped accepting until that TTL
// runs out. It travels on the same "policies.{projectId}.changed" subject as
// every other cache-invalidating change.
const CredentialChangeKind = "credential"

// SchemaChangeKind is the Kind carried when DDL reshapes a project's tables.
// The engine caches a project's schema for thirty minutes and evicts it on
// this subject, so without the event a new table stays invisible until the
// TTL runs out (EXC-437).
const SchemaChangeKind = "schema"

// SuspensionChangeKind is the Kind carried when a project's standing changes:
// its owner is suspended or unsuspended (EXC-845), or the project completes a
// pause or a resume (EXC-293). The engine and the auth service cache a
// project's database credentials and info; on this event they forget
// everything held for the project, so the next request asks the control plane
// again and is refused (or served again) at once instead of when the cache
// runs out. The engine also closes the project's open realtime WebSockets with
// close code 4503, reason project_unavailable, and refuses new ones with
// project_paused while the project is paused (excalibase-graphql
// PolicyChangeSubscriber.java:361-362 closeProjectUnavailable for any kind but
// the routine ones and credential; reachOf at :372-385; closing in WsRuntime.java:255).
const SuspensionChangeKind = "suspension"
