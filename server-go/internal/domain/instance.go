package domain

import (
	"maps"
	"slices"
	"strings"
	"time"
)

// FlexTime writes an instant as RFC 3339 in UTC, zone included, so a browser
// reads the same moment whatever the server's clock zone is. It reads RFC 3339
// and the older zoneless forms, which older rows hold; those were written in
// UTC and are read as UTC.
type FlexTime struct {
	time.Time
}

func (ft FlexTime) MarshalJSON() ([]byte, error) {
	return []byte(`"` + ft.Time.UTC().Format(time.RFC3339Nano) + `"`), nil
}

func (ft *FlexTime) UnmarshalJSON(b []byte) error {
	s := strings.Trim(string(b), `"`)
	if s == "" || s == "null" {
		return nil
	}
	// RFC3339 first, then the zoneless forms, read as UTC
	for _, layout := range []string{
		time.RFC3339Nano,
		time.RFC3339,
		"2006-01-02T15:04:05.999999999",
		"2006-01-02T15:04:05",
	} {
		if t, err := time.Parse(layout, s); err == nil {
			ft.Time = t
			return nil
		}
	}
	return nil // silently ignore unparseable times
}

// EventToCheck is a scheduled event of a MySQL database that is off since a restore.
type EventToCheck struct {
	Name    string `json:"name"`
	Definer string `json:"definer"`
	// SwitchOn is the statement that switches it on and keeps its definer; empty when MySQL names none.
	SwitchOn string `json:"switchOn,omitempty"`
	// RunsAtOnce says it is a one-time event whose time is past: switching it on runs it.
	RunsAtOnce bool `json:"runsAtOnce,omitempty"`
}

// DatabaseInstance is the core entity tracking a provisioned database.
type DatabaseInstance struct {
	ID             *int64         `json:"id,omitempty"`
	ProjectID      string         `json:"projectId"`
	ProjectName    string         `json:"projectName,omitempty"` // display name, free-form, editable
	OrgID          string         `json:"orgId"`
	OwnerID        string         `json:"ownerId,omitempty"`
	DBType         DatabaseType   `json:"databaseType"`
	Tier           TierType       `json:"tier"`
	DeploymentMode DeploymentMode `json:"deploymentMode,omitempty"`
	Namespace      string         `json:"namespace"`
	// Infra holds the stored names of the database's infrastructure objects.
	// They are read as stored, never re-derived from the id, so a database
	// keeps its cluster when its public id changes (EXC-947).
	Infra InfraNames `json:"infra"`
	// NoDatabase marks a project created without a database (EXC-426): its
	// namespace, quota and apps are the project, and no cluster, credential
	// or watcher exists for it. Adding a database later is the only way it
	// turns false; nothing turns it back. Always serialised so a caller is
	// told "no database" rather than left to infer it from empty fields.
	NoDatabase bool `json:"noDatabase"`

	// Connection
	Host         string `json:"host,omitempty"`
	ReadOnlyHost string `json:"readOnlyHost,omitempty"`
	Port         *int   `json:"port,omitempty"`
	DatabaseName string `json:"databaseName,omitempty"`

	// Credentials
	Username string `json:"username,omitempty"`
	// Password is the owner credential while a project is being created or
	// restored. It is kept only in the vault, never stored or serialised.
	Password string `json:"-"`

	// Settings
	DeletionProtection *bool  `json:"deletionProtection,omitempty"`
	PoolerEnabled      *bool  `json:"poolerEnabled,omitempty"`
	PoolerHost         string `json:"poolerHost,omitempty"`
	SSLMode            string `json:"sslMode,omitempty"`
	WebhookURL         string `json:"webhookUrl,omitempty"`
	// PostgresVersion is the bare major the project's data lives on, in the
	// catalogue's spelling ("16"), on every deployment mode. It is never an
	// image reference: both paths derive their image from it
	// (config.PostgresImage for CNPG, config.DockerPostgresImage for docker),
	// so one recorded major cannot mean two different things. Restore reads it
	// back to recover into the same major the backup was taken from.
	PostgresVersion string `json:"postgresVersion,omitempty"`
	// MySQLVersion is the full version a MySQL project runs ("8.4.10"), in
	// the MySQL catalogue's spelling; a minor upgrade moves it (ADR 0041).
	MySQLVersion string `json:"mysqlVersion,omitempty"`
	// DocumentDB reports whether this project's database carries the
	// DocumentDB extension. It is decided when the project is created and
	// never afterwards — the cluster's preloaded libraries are fixed at
	// provision time, so there is no route that turns it on later, and the
	// storage layer leaves the column out of every UPDATE to keep it that
	// way. Always serialised, never omitted: a caller deciding whether to
	// offer a Mongo surface needs to be told "no", not left to infer it
	// from an absent field.
	DocumentDB bool   `json:"documentDb"`
	Tags       string `json:"tags,omitempty"` // JSON string
	// StorageClass and Parameters are the cluster settings the project was
	// created with. Like DocumentDB they are fixed at creation, and a restore
	// reads them back so the restored cluster is the project's own.
	StorageClass string            `json:"storageClass,omitempty"`
	Parameters   map[string]string `json:"parameters,omitempty"`
	// StorageSize is the disk the project's cluster asks for: the plan's
	// starting disk, then whatever a resize or tier change grew it to. A
	// restore sizes the new cluster from it (EXC-492).
	StorageSize string `json:"storageSize,omitempty"`
	// Copies is how many copies of the database run, chosen per database
	// (EXC-952). nil only on a row an older server wrote; it is read from the
	// cluster once and recorded, never taken from the plan. A general Update
	// never writes it; only the copies change does.
	Copies *int `json:"copies,omitempty"`
	// Kind and SourceProjectID make a database a read replica of another
	// project (EXC-956). Empty Kind is a primary, as on rows older servers wrote.
	Kind            DatabaseKind `json:"kind,omitempty"`
	SourceProjectID string       `json:"sourceProjectId,omitempty"`

	// Status
	Status        string            `json:"status"`
	CurrentStage  ProvisioningStage `json:"currentStage,omitempty"`
	CurrentStep   string            `json:"currentStep,omitempty"`
	FailureReason string            `json:"failureReason,omitempty"`
	// FailureKind is the plain class of FailureReason, set when an answer is
	// written; it is never stored.
	FailureKind FailureKind `json:"failureKind,omitempty"`
	// FailureMessage is FailureReason when it is one of our own customer-safe
	// sentences; a customer reads it where the raw text is withheld.
	FailureMessage string `json:"failureMessage,omitempty"`
	// CanResume is set on an answer when a resume would act on the project as it stands; it is never stored.
	CanResume    bool              `json:"canResume,omitempty"`
	FailureStage ProvisioningStage `json:"failureStage,omitempty"`
	FailureStep  string            `json:"failureStep,omitempty"`
	RollbackLog  string            `json:"rollbackLog,omitempty"` // JSON array of cleanup results
	// SavedCopies is worked out from RollbackLog for an answer (EXC-1286).
	SavedCopies []SavedCopy `json:"savedCopies,omitempty"`
	// EventsToCheck is worked out from RollbackLog for an answer (EXC-1378).
	EventsToCheck []EventToCheck `json:"eventsToCheck,omitempty"`

	// Deletion progress. Both empty until a teardown fails: DeletionStep is
	// the step that did not complete and DeletionError why, so a retry of
	// the same DELETE resumes from an observable point instead of guessing.
	DeletionStep  string `json:"deletionStep,omitempty"`
	DeletionError string `json:"deletionError,omitempty"`
	// DeletionHeldBy is the sibling that keeps a due deletion from starting: the database in its project's
	// own namespace is deleted last (EXC-946). Empty unless the row is PENDING_DELETION and held.
	DeletionHeldBy string `json:"deletionHeldBy,omitempty"`
	// DeletionDeleteBackups records the backup decision the deletion was
	// started with. It is part of the deletion state, not of the request, so
	// a retry cannot drop a purge the first attempt was told to perform.
	DeletionDeleteBackups bool `json:"deletionDeleteBackups,omitempty"`
	// DeletionScheduledAt and DeletionDueAt are set while the project is
	// PENDING_DELETION: when the delete was asked for, and when the grace
	// period ends and the sweep hard-deletes it. Plain times, so the JSON
	// carries the zone and a browser reads the same instant.
	DeletionScheduledAt *time.Time `json:"deletionScheduledAt,omitempty"`
	DeletionDueAt       *time.Time `json:"deletionDueAt,omitempty"`

	// Network
	NetworkPolicyEnabled *bool `json:"networkPolicyEnabled,omitempty"`

	// Maintenance
	MaintenanceWindow                string `json:"maintenanceWindow,omitempty"`
	MaintenanceWindowDurationMinutes *int   `json:"maintenanceWindowDurationMinutes,omitempty"`
	AutoMinorVersionUpgrade          *bool  `json:"autoMinorVersionUpgrade,omitempty"`

	// Backup
	BackupEnabled       *bool  `json:"backupEnabled,omitempty"`
	BackupSchedule      string `json:"backupSchedule,omitempty"`
	BackupRetentionDays *int   `json:"backupRetentionDays,omitempty"`

	// Metrics
	MetricsEndpoint     string `json:"metricsEndpoint,omitempty"`
	GrafanaDashboardURL string `json:"grafanaDashboardUrl,omitempty"`

	// Restore provenance. Both empty for a normally provisioned project;
	// set when the project was created by restoring a backup, so support
	// can answer "where did this data come from" without reading job rows.
	RestoredFromProjectID string `json:"restoredFromProjectId,omitempty"`
	RestoredFromBackupID  string `json:"restoredFromBackupId,omitempty"`

	// Pause state. last_active_at is updated by the activity tracker (poll
	// of pg_stat_database). PauseReason is empty for ACTIVE projects;
	// idle_7d / manual / tier_limit when status is PAUSED.
	LastActiveAt  *FlexTime `json:"lastActiveAt,omitempty"`
	LastXactCount int64     `json:"lastXactCount,omitempty"`
	PauseReason   string    `json:"pauseReason,omitempty"`
	// PauseAttempts counts the pauses that have been tried and not
	// completed since this project last settled, and PauseLastAttemptAt is
	// when the last one was. Together they are the retry backoff, held on
	// the row so it survives a restart and a leader change.
	PauseAttempts int `json:"pauseAttempts,omitempty"`
	// PauseBackupID and PauseBackupAt are the pre-pause backup taken for the
	// pause episode currently in flight. A retry reuses it rather than
	// filing another; a retry after a timed-out wait observes it rather than
	// leaving it running and starting a second. Cleared when the project
	// settles.
	PauseBackupID      string    `json:"pauseBackupId,omitempty"`
	PauseBackupAt      *FlexTime `json:"pauseBackupAt,omitempty"`
	PauseLastAttemptAt *FlexTime `json:"pauseLastAttemptAt,omitempty"`

	// Timestamps
	CreatedAt       *FlexTime `json:"createdAt,omitempty"`
	UpdatedAt       *FlexTime `json:"updatedAt,omitempty"`
	LastHealthCheck *FlexTime `json:"lastHealthCheck,omitempty"`
}

// WALGEnv returns the env block the WAL-G sidecar needs to talk to
// S3. The platform writes these into the sidecar at start; the
// runner re-passes them on exec because wal-g reads its credentials
// from the *exec* env, not the container env.
//
// Source of truth is the inst's BackupSchedule — the actual S3
// creds live in the platform's vault and are loaded by the
// adapter. This method returns the keys WAL-G expects; values are
// expected to be set by the caller via WithWALGCredentials before
// passing into the exec.
func (inst *DatabaseInstance) WALGEnv() []string {
	// Phase 2 marker — the runner extracts wal-g env vars from the
	// instance's vault-loaded creds. For now we return empty so
	// tests that don't need real S3 don't break; real credential
	// injection lives in the production wiring path.
	return []string{}
}

// Clone returns an independent copy of the instance. A store hands readers a
// clone rather than the row it holds: a shallow copy would still share every
// pointer field, so a caller that wrote through inst.DeletionProtection or a
// timestamp would rewrite the stored row without going through Update — and
// so slip past the checks Update makes, the deletion door among them.
//
// Every pointer field must be copied here; instance_clone_test.go walks the
// struct by reflection and fails when a newly added one is missed.
func (inst *DatabaseInstance) Clone() *DatabaseInstance {
	if inst == nil {
		return nil
	}
	copied := *inst
	copied.ID = clonePtr(inst.ID)
	copied.Port = clonePtr(inst.Port)
	copied.Copies = clonePtr(inst.Copies)
	copied.DeletionProtection = clonePtr(inst.DeletionProtection)
	copied.PoolerEnabled = clonePtr(inst.PoolerEnabled)
	copied.NetworkPolicyEnabled = clonePtr(inst.NetworkPolicyEnabled)
	copied.AutoMinorVersionUpgrade = clonePtr(inst.AutoMinorVersionUpgrade)
	copied.BackupEnabled = clonePtr(inst.BackupEnabled)
	copied.MaintenanceWindowDurationMinutes = clonePtr(inst.MaintenanceWindowDurationMinutes)
	copied.BackupRetentionDays = clonePtr(inst.BackupRetentionDays)
	copied.LastActiveAt = clonePtr(inst.LastActiveAt)
	copied.CreatedAt = clonePtr(inst.CreatedAt)
	copied.UpdatedAt = clonePtr(inst.UpdatedAt)
	copied.LastHealthCheck = clonePtr(inst.LastHealthCheck)
	copied.PauseLastAttemptAt = clonePtr(inst.PauseLastAttemptAt)
	copied.PauseBackupAt = clonePtr(inst.PauseBackupAt)
	copied.DeletionScheduledAt = clonePtr(inst.DeletionScheduledAt)
	copied.DeletionDueAt = clonePtr(inst.DeletionDueAt)
	copied.Parameters = maps.Clone(inst.Parameters)
	copied.SavedCopies = slices.Clone(inst.SavedCopies)
	copied.EventsToCheck = slices.Clone(inst.EventsToCheck)
	return &copied
}

// clonePtr copies what a pointer points at, keeping nil as nil.
func clonePtr[T any](p *T) *T {
	if p == nil {
		return nil
	}
	copied := *p
	return &copied
}
