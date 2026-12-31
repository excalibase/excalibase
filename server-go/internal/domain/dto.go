package domain

import (
	"errors"
	"fmt"
	"time"

	"github.com/excalibase/provisioning-poc/internal/migrationcheck"
)

// DTOs for API request/response

// --- Provisioning ---

type ProvisioningRequest struct {
	ProjectName     string                   `json:"projectName"`
	OrgID           string                   `json:"orgId"`
	OwnerID         string                   `json:"ownerId,omitempty"` // set by handler from auth context
	DBType          DatabaseType             `json:"databaseType"`
	Backup          *BackupSettings          `json:"backup,omitempty"`
	Pooler          *PoolerSettings          `json:"pooler,omitempty"`
	Network         *NetworkConfig           `json:"network,omitempty"`
	Maintenance     *MaintenanceWindowConfig `json:"maintenance,omitempty"`
	Parameters      map[string]string        `json:"parameters,omitempty"`
	Tags            map[string]string        `json:"tags,omitempty"`
	WebhookURL      string                   `json:"webhookUrl,omitempty"`
	StorageClass    string                   `json:"storageClassName,omitempty"`
	PostgresVersion string                   `json:"postgresVersion,omitempty"`
	// MySQLVersion is the catalogue version a MySQL project is created on;
	// empty takes the catalogue's newest (ADR 0041).
	MySQLVersion   string `json:"mysqlVersion,omitempty"`
	DatabaseName   string `json:"databaseName,omitempty"`
	MasterUsername string `json:"masterUsername,omitempty"`
	ParameterGroup string `json:"parameterGroupName,omitempty"`
	// DocumentDB asks for a project whose image carries the DocumentDB
	// extension. It is a create-time choice and only a create-time choice: the
	// image a cluster runs is fixed when the cluster is provisioned, so a
	// project cannot be turned into a DocumentDB project afterwards. Only
	// majors the catalogue marks as DocumentDB-capable accept it; creating the
	// extension in the database is EXC-409.
	DocumentDB bool `json:"documentDb,omitempty"`
	// Copies is how many copies of the database run (EXC-952). Left out, a
	// database runs one copy while per-database copies are on. It is refused
	// while they are off, never ignored.
	Copies *int `json:"copies,omitempty"`
	// NoDatabase creates the project without a database (EXC-426): its
	// namespace and quota only. None of the database fields may be set with
	// it, and a database is added later with POST .../database.
	NoDatabase bool `json:"noDatabase,omitempty"`
	// IntoExistingNamespace builds the database inside the namespace the
	// project already has, so a rollback removes the database's resources
	// one by one and never the namespace holding the project's apps. Set by
	// the add-database path only; never read from a caller.
	IntoExistingNamespace bool `json:"-"`
	// ServerlessChoice is the caller's choice (EXC-996): true for a database that
	// sleeps when idle, false for always-on, left out for the plan's default
	// (serverless on Free where the platform offers it, always-on otherwise).
	ServerlessChoice *bool `json:"serverless,omitempty"`
	// Serverless creates the database for the warm pool (EXC-994). Settled from
	// ServerlessChoice by the platform; never read from a caller.
	Serverless bool `json:"-"`
	// ContainerID is the project container a database is added to (EXC-946): the
	// database is built in a namespace of its own, fenced to that container's
	// apps. Set by the container add path only; never read from a caller.
	ContainerID string `json:"-"`
	// OwnerPassword is the password the database owner is created with:
	// the one the caller chose, or one the handler generated so that the
	// create answer can show it once (EXC-759). Never serialised.
	OwnerPassword string `json:"-"`
}

type BackupSettings struct {
	Enabled   bool           `json:"enabled"`
	Schedule  string         `json:"schedule,omitempty"`
	Retention int            `json:"retention,omitempty"`
	S3        *S3Credentials `json:"s3,omitempty"`
}

type S3Credentials struct {
	AccessKeyID     string `json:"accessKeyId"`
	SecretAccessKey string `json:"secretAccessKey"`
	Bucket          string `json:"bucket"`
	Region          string `json:"region,omitempty"`
	Endpoint        string `json:"endpoint,omitempty"`
	// SessionToken and ExpiresAt are set only on temporary credentials the
	// platform minted for one project's prefix; no client can supply them.
	SessionToken string    `json:"-"`
	ExpiresAt    time.Time `json:"-"`
	// IssuedBy fingerprints the platform key the credential was derived from.
	IssuedBy string `json:"-"`
}

type PoolerSettings struct {
	Enabled  bool   `json:"enabled"`
	PoolMode string `json:"poolMode,omitempty"`
	PoolSize int    `json:"poolSize,omitempty"`
}

type NetworkConfig struct {
	AllowedCIDRs  []string `json:"allowedCidrs,omitempty"`
	AllowedPorts  []int    `json:"allowedPorts,omitempty"`
	PolicyEnabled bool     `json:"policyEnabled"`
}

type MaintenanceWindowConfig struct {
	Window          string `json:"window,omitempty"`
	DurationMinutes int    `json:"durationMinutes,omitempty"`
	// KeepWindow is set when the caller names neither the window nor its length,
	// so both stay as stored.
	KeepWindow bool `json:"-"`
	// AutoUpgrade is nil when the caller names no choice: the database keeps
	// its current setting, and a database with none takes part.
	AutoUpgrade *bool `json:"autoMinorVersionUpgrade,omitempty"`
	// LastSkip is why the updates last left the database alone; read only.
	LastSkip *MaintenanceSkip `json:"lastSkip,omitempty"`
	// NextRunAt is when the window next opens (UTC); read only, absent while
	// the database is opted out of the updates.
	NextRunAt *time.Time `json:"nextRunAt,omitempty"`
	// MinDurationMinutes is the shortest window the server accepts; read only.
	MinDurationMinutes int `json:"minDurationMinutes,omitempty"`
	// WindowTooShort is set when the stored window is under the minimum; read only.
	WindowTooShort bool `json:"windowTooShort,omitempty"`
}

type ProvisioningResponse struct {
	ProjectID    string            `json:"projectId"`
	ProjectName  string            `json:"projectName,omitempty"`
	Status       string            `json:"status"`
	CurrentStage ProvisioningStage `json:"currentStage"`
	// Namespace and Host are cluster-internal and never in an answer.
	Namespace      string            `json:"-"`
	Host           string            `json:"-"`
	Port           *int              `json:"port,omitempty"`
	DatabaseName   string            `json:"databaseName,omitempty"`
	FailureReason  string            `json:"failureReason,omitempty"`
	FailureKind    FailureKind       `json:"failureKind,omitempty"`
	FailureMessage string            `json:"failureMessage,omitempty"`
	FailureStage   ProvisioningStage `json:"failureStage,omitempty"`
	FailureStep    string            `json:"failureStep,omitempty"`
	RollbackLog    string            `json:"rollbackLog,omitempty"`
	CreatedAt      *FlexTime         `json:"createdAt,omitempty"`
	NoDatabase     bool              `json:"noDatabase"`
}

// --- Credentials ---

type CredentialsResponse struct {
	ProjectID    string `json:"projectId"`
	Host         string `json:"host,omitempty"`
	ReadOnlyHost string `json:"readOnlyHost,omitempty"`
	Port         int    `json:"port"`
	DatabaseName string `json:"databaseName"`
	Username     string `json:"username"`
	// Password (and ReaderPassword below) is set only in the answer to a create or a reset, once; the
	// credentials route never carries it (EXC-759, EXC-1090).
	Password      string `json:"password,omitempty"`
	SSLMode       string `json:"sslMode"`
	ConnectionURL string `json:"connectionUrl"`
	// Engine is "mysql" for a MySQL project, absent for Postgres; JDBCURL is
	// its Connector/J URL.
	Engine  string `json:"engine,omitempty"`
	JDBCURL string `json:"jdbcUrl,omitempty"`
	// ReaderUsername and ReaderPassword are the SELECT-only login the read
	// address names (EXC-675), when the project has one.
	ReaderUsername string `json:"readerUsername,omitempty"`
	ReaderPassword string `json:"readerPassword,omitempty"`
	// StaleReplicas names read replicas whose saved read-only login a rotation that changed it could not bring
	// up to date, each with a fixed reason: they keep the old password, which no longer opens the database,
	// until a later rotation saves it again (EXC-956). ReplicasUnchecked is set instead when the replicas could
	// not be listed at all, so nothing is known of them.
	StaleReplicas     []StaleReplica `json:"staleReplicas,omitempty"`
	ReplicasUnchecked bool           `json:"replicasUnchecked,omitempty"`
	// CopiesCatchingUp counts database copies that were not ready when the passwords changed. The reset
	// succeeded; sessions on those copies opened with the old password end as soon as each is ready.
	CopiesCatchingUp int `json:"copiesCatchingUp,omitempty"`
	// OldSessionsOpen is set when the passwords changed but the primary or a ready copy could not end the sessions
	// opened with the old ones; resetting again tries once more.
	OldSessionsOpen bool `json:"oldSessionsOpen,omitempty"`
}

// The reasons a replica is stale after a rotation. They are fixed codes, never prose.
const (
	StaleReasonReadFailed   = "read_failed"
	StaleReasonRefileFailed = "refile_failed"
	StaleReasonReplayLate   = "replay_timeout"
)

// StaleReplica is a read replica a rotation could not bring up to date, and why.
type StaleReplica struct {
	ReplicaID string `json:"replicaId"`
	Reason    string `json:"reason"`
}

type CredentialsData struct {
	Host         string `json:"host"`
	ReadOnlyHost string `json:"readOnlyHost,omitempty"`
	Port         int    `json:"port"`
	DatabaseName string `json:"databaseName"`
	Username     string `json:"username"`
	Password     string `json:"password"`
	SSLMode      string `json:"sslMode,omitempty"`
}

// --- Metrics ---

type DatabaseMetrics struct {
	ProjectID         string    `json:"projectId"`
	Timestamp         *FlexTime `json:"timestamp,omitempty"`
	Status            string    `json:"status,omitempty"`
	HealthStatus      string    `json:"healthStatus,omitempty"`
	MetricsAvailable  bool      `json:"metricsAvailable"`
	UnavailableReason *string   `json:"unavailableReason"`

	// Resource usage (from metrics-server — null if unavailable)
	CPUUsagePercent    *float64 `json:"cpuUsagePercent"`
	MemoryUsagePercent *float64 `json:"memoryUsagePercent"`
	DiskUsagePercent   *float64 `json:"diskUsagePercent"`
	CPUUsageCores      *float64 `json:"cpuUsageCores"`
	MemoryUsageMB      *int64   `json:"memoryUsageMB"`
	DiskUsageGB        *int64   `json:"diskUsageGB"`
	// Disk figures are the fullest instance's data volume, as df reads it in
	// the database container (EXC-651).
	DiskUsedBytes *int64 `json:"diskUsedBytes"`
	DiskSizeBytes *int64 `json:"diskSizeBytes"`
	// DiskCountsDataOnly says the figures are the customer's own data against the plan's disk (EXC-1260).
	DiskCountsDataOnly bool `json:"-"`
	// DiskLineBytes is the size the files of a database over its plan's disk may reach while it takes writes.
	DiskLineBytes int64 `json:"-"`
	// DiskHeld says the database is held read-only for its disk.
	DiskHeld bool `json:"-"`

	// Database metrics (from CNPG port 9187)
	ActiveConnections *int `json:"activeConnections"`
	IdleConnections   *int `json:"idleConnections"`
	MaxConnections    *int `json:"maxConnections"`
	// ConnectionsUnavailableReason says why the connection figures are null: the database could not
	// be asked, which on a database that is out of free connections is when they matter most (EXC-1144).
	// It is only on a live read; stored samples keep the null.
	ConnectionsUnavailableReason *string `json:"connectionsUnavailableReason"`
	// ConnectionsUsedPercent is the busiest instance's sessions as a share of max_connections. The
	// sampler checks it against the alert rule; it is neither stored nor sent.
	ConnectionsUsedPercent *float64 `json:"-"`
	// ConnectionsHeldUnsigned says the database is full of connections that never signed in (EXC-1471).
	ConnectionsHeldUnsigned bool `json:"-"`
	// ConnectionsUnsure is a full database of which one reading cannot say who fills it.
	ConnectionsUnsure bool     `json:"-"`
	QueriesPerSecond  *float64 `json:"queriesPerSecond"`
	AvgQueryLatencyMs *float64 `json:"averageQueryLatencyMs"`
	SlowQueryCount    *int     `json:"slowQueryCount"`
	DatabaseSizeGB    *int64   `json:"databaseSizeGB"`
	// DatabaseSizeBytes is exact; a DocumentDB project counts the postgres
	// database its documents live in as well as app (EXC-531).
	DatabaseSizeBytes *int64 `json:"databaseSizeBytes"`

	// Backup
	LastBackupTime *FlexTime `json:"lastBackupTime"`
	NextBackupTime *FlexTime `json:"nextBackupTime"`

	// Resource limits (from tier config)
	CPULimitCores *float64 `json:"cpuLimitCores"`
	MemoryLimitMB *int64   `json:"memoryLimitMB"`
	StorageLimit  *string  `json:"storageLimit"`
	InstanceCount *int     `json:"instanceCount"`

	// Per-pod breakdown (from metrics-server)
	Pods []PodMetrics `json:"pods,omitempty"`
}

type PodMetrics struct {
	Name          string  `json:"name"`
	Role          string  `json:"role"` // "primary" or "replica"
	CPUCores      float64 `json:"cpuCores"`
	CPULimitCores float64 `json:"cpuLimitCores"`
	MemoryMB      int64   `json:"memoryMB"`
	MemoryLimitMB int64   `json:"memoryLimitMB"`
}

type MetricsHistory struct {
	ProjectID   string            `json:"projectId"`
	Metrics     []DatabaseMetrics `json:"metrics"`
	TotalPoints int               `json:"totalPoints"`
}

// --- Backup ---

type BackupConfig struct {
	Enabled       bool   `json:"enabled"`
	Schedule      string `json:"schedule"`
	RetentionDays int    `json:"retentionDays"`
	LastBackup    string `json:"lastBackup,omitempty"`
}

type BackupRecord struct {
	ID        string `json:"id"`
	ProjectID string `json:"projectId"`
	Timestamp string `json:"timestamp"`
	Type      string `json:"type"`   // MANUAL, SCHEDULED
	Status    string `json:"status"` // IN_PROGRESS, COMPLETED, FAILED
	// PostgresVersion is the major the backup was taken on; empty for one
	// taken before records said, which is the project's first major.
	PostgresVersion string `json:"postgresVersion,omitempty"`
}

// BackupSchedule is the persistent record driving the platform's
// scheduled-backup cron. RetentionDays is informational only at the
// scheduler layer — adapters consult it when deciding what to prune.
type BackupSchedule struct {
	ProjectID     string `json:"projectId"`
	Cron          string `json:"cron"`
	RetentionDays int    `json:"retentionDays"`
	Enabled       bool   `json:"enabled"`
}

// Restore job statuses. Source of truth is the `status` column on
// restore_jobs.
const (
	RestoreStatusRunning   = "RUNNING"
	RestoreStatusCompleted = "COMPLETED"
	RestoreStatusFailed    = "FAILED"
)

// The phases a restore job reports as its currentStep. They are codes a
// client turns into words; nothing else is ever written there.
const (
	RestoreStepRestoring      = "RESTORING_DATABASE"
	RestoreStepSafetyBackup   = "SAFETY_BACKUP"
	RestoreStepStoppingWrites = "STOPPING_WRITES"
	RestoreStepReplacing      = "REPLACING_DATABASE"
	RestoreStepChecking       = "CHECKING_DATABASE"
	RestoreStepRollingBack    = "ROLLING_BACK"
	RestoreStepRestoreStopped = "RESTORE_INTERRUPTED"
	// RestoreStepSourceBackup is a copy of now backing its source up (EXC-667).
	RestoreStepSourceBackup = "SOURCE_BACKUP"
	// RestoreStepLoadingHeldBackup is a new database a held backup is being loaded into (EXC-944); the loader holds its lease.
	RestoreStepLoadingHeldBackup = "LOADING_HELD_BACKUP"
)

// RestoreJob is the persisted state of a restore-into-new-project run.
// Returned synchronously from POST /api/projects/.../backup/restore so
// the caller can poll status via GET /api/projects/.../restore/{jobId}.
type RestoreJob struct {
	ID              string `json:"id"`
	SourceProjectID string `json:"sourceProjectId"`
	// NewProjectID is the generated id of the project the restore creates.
	// The client learns it here — it never supplies it.
	NewProjectID   string `json:"newProjectId"`
	NewProjectName string `json:"newProjectName,omitempty"`
	// Mode is new_project, or in_place when the restore replaces the source
	// project's own database; NewProjectID is then the source itself.
	Mode        string `json:"mode"`
	Status      string `json:"status"` // RUNNING | COMPLETED | FAILED
	CurrentStep string `json:"currentStep,omitempty"`
	TargetKind  string `json:"targetKind"` // latest | time | xid | lsn | name | backup
	TargetValue string `json:"targetValue,omitempty"`
	// Request is what the driving process restores from. It is not stored: a
	// job whose driver dies is failed, never resumed from its row.
	Request       RestoreRequest `json:"-"`
	FailureReason string         `json:"failureReason,omitempty"`
	// Owner names the platform process driving this job. Only that process
	// may write progress onto it, so a replica restarting mid-deploy cannot
	// fail a restore one of its peers is still running.
	Owner string `json:"-"`
	// HeartbeatAt is when the owner last proved it was alive. A job whose
	// heartbeat has gone stale is abandoned and may be failed by any replica.
	HeartbeatAt string `json:"-"`
	CreatedAt   string `json:"createdAt"`
	UpdatedAt   string `json:"updatedAt"`
}

// SavedCopy is a backup a restore took of a stopped project's database before
// replacing it: it holds what was written until WrittenUntil.
type SavedCopy struct {
	BackupID     string `json:"backupId"`
	WrittenUntil string `json:"writtenUntil"`
}

// RestoreTargetKind extracts the canonical target kind from a
// RestoreRequest. Used by the orchestrator when persisting RestoreJob.
func (r RestoreRequest) RestoreTargetKind() (kind, value string) {
	switch {
	case r.CopyNow:
		return RestoreTargetNow, ""
	case r.TargetTime != nil:
		return "time", r.TargetTime.RecoveryTime()
	case r.TargetXID != "":
		return "xid", r.TargetXID
	case r.TargetLSN != "":
		return "lsn", r.TargetLSN
	case r.TargetName != "":
		return "name", r.TargetName
	case r.BackupID != "":
		return "backup", r.BackupID
	}
	return "latest", ""
}

// RestoreRequest controls a point-in-time / latest restore into a new
// project. Exactly one of TargetTime / TargetXID / TargetLSN / TargetName
// may be set; absence of all four means "restore to latest". Validate()
// enforces the single-target rule so handlers can fail fast.
type RestoreRequest struct {
	BackupID   string     `json:"backupId,omitempty"`
	TargetTime *ZonedTime `json:"targetTime,omitempty"`
	TargetXID  string     `json:"targetXid,omitempty"`
	TargetLSN  string     `json:"targetLsn,omitempty"`
	TargetName string     `json:"targetName,omitempty"`
	// NewProjectName is the display name for the restored project. It is
	// the only naming the caller controls.
	NewProjectName string `json:"newProjectName,omitempty"`
	// TargetProjectID is the id the restored project is registered under.
	// The platform generates it the same way a provision does and it is
	// never read from the request body — a caller who could name it could
	// repoint another tenant's project (EXC-415).
	TargetProjectID string `json:"-"`
	// Mode chooses between a copy in a new project (the default) and
	// replacing this project's database (in_place), which a plan with no free
	// project slot can still do.
	Mode string `json:"mode,omitempty"`
	// ConfirmReplace is the caller's explicit consent that an in-place
	// restore discards everything written after the restore point.
	ConfirmReplace bool `json:"confirmReplace,omitempty"`
	// CopyNow copies the database as it is when the job runs: the source is
	// backed up first and the copy restored from that backup (EXC-667). Only
	// the copy route sets it; a restore body cannot.
	CopyNow bool `json:"-"`
	// Copy marks a job filed by the copy route, so it is checked as a copy
	// again when it runs. Never read from a body.
	Copy bool `json:"-"`
}

// Restore modes.
const (
	RestoreModeNewProject = "new_project"
	RestoreModeInPlace    = "in_place"
)

var (
	// ErrRestoreModeUnknown refuses a mode other than new_project or in_place.
	ErrRestoreModeUnknown = errors.New("restore request: mode must be new_project or in_place")
	// ErrRestoreReplaceUnconfirmed refuses an in-place restore the caller has
	// not confirmed: it discards the project's current data.
	ErrRestoreReplaceUnconfirmed = errors.New("restoring into this project replaces its current data; confirm the replace to continue")
)

// InPlace reports whether the restore replaces the source project's database.
func (r RestoreRequest) InPlace() bool { return r.Mode == RestoreModeInPlace }

// AsksForLatestBackup reports whether the request names no backup and no
// point: the caller left "which one" to the platform, which means the newest
// completed backup, never the end of the archive.
func (r RestoreRequest) AsksForLatestBackup() bool {
	return r.BackupID == "" && r.TargetTime == nil && r.TargetXID == "" && r.TargetLSN == "" && r.TargetName == "" && !r.CopyNow
}

// ModeOrDefault is the mode a job records: new_project unless in_place.
func (r RestoreRequest) ModeOrDefault() string {
	if r.InPlace() {
		return RestoreModeInPlace
	}
	return RestoreModeNewProject
}

// Validate enforces the single-target invariant. Operationally the
// most common ask is "restore to just before the bad migration ran"
// which maps to TargetXID or TargetLSN — neither is supported by the
// pre-Phase-1 API. Shipping the union now (even if only TargetTime is
// wired in CNPG) avoids breaking the public surface in Phase 2/3.
func (r RestoreRequest) Validate() error {
	count := 0
	if r.TargetTime != nil {
		count++
	}
	if r.TargetXID != "" {
		count++
	}
	if r.TargetLSN != "" {
		count++
	}
	if r.TargetName != "" {
		count++
	}
	if count > 1 {
		return errors.New("restore request: at most one of targetTime, targetXid, targetLsn, targetName may be set")
	}
	if r.CopyNow && (count > 0 || r.BackupID != "" || r.InPlace()) {
		return errors.New("restore request: a copy of now takes no other target and is never in place")
	}
	switch r.Mode {
	case "", RestoreModeNewProject:
	case RestoreModeInPlace:
		if !r.ConfirmReplace {
			return ErrRestoreReplaceUnconfirmed
		}
		return validateRecoveryTarget(r)
	default:
		return ErrRestoreModeUnknown
	}
	if _, ok := NormalizeProjectName(r.NewProjectName); !ok {
		return fmt.Errorf("restore request: newProjectName is required and must be %d characters or fewer", MaxProjectNameLength)
	}
	return validateRecoveryTarget(r)
}

// RecoveryTarget returns the CNPG `recoveryTarget` map (or nil for
// "latest") so the K8s adapter can render the bootstrap recovery spec.
// Docker-mode adapter renders WAL-G `recovery.signal` flags from the
// same fields.
func (r RestoreRequest) RecoveryTarget() map[string]interface{} {
	switch {
	case r.TargetTime != nil:
		return map[string]interface{}{"targetTime": r.TargetTime.RecoveryTime()}
	case r.TargetXID != "":
		return map[string]interface{}{"targetXID": r.TargetXID}
	case r.TargetLSN != "":
		return map[string]interface{}{"targetLSN": r.TargetLSN}
	case r.TargetName != "":
		return map[string]interface{}{"targetName": r.TargetName}
	}
	return nil
}

// --- Performance ---

type PerformanceSummary struct {
	// ActiveConnections is the client sessions of the database, the figure the
	// Metrics tab shows, and MaxConnections the database's own limit (EXC-1081).
	ActiveConnections *int     `json:"activeConnections"`
	MaxConnections    *int     `json:"maxConnections"`
	CacheHitRatio     *float64 `json:"cacheHitRatio"`
	DatabaseSize      string   `json:"databaseSize,omitempty"`
	SlowQueryCount    *int     `json:"slowQueryCount"`
	AvgQueryTimeMs    *float64 `json:"avgQueryTimeMs"`
	Available         bool     `json:"available"`
	UnavailableReason string   `json:"unavailableReason,omitempty"`
}

type QueryStat struct {
	Query           string  `json:"query"`
	Calls           int64   `json:"calls"`
	TotalExecTimeMs float64 `json:"totalExecTimeMs"`
	AvgExecTimeMs   float64 `json:"avgExecTimeMs"`
	MinExecTimeMs   float64 `json:"minExecTimeMs"`
	MaxExecTimeMs   float64 `json:"maxExecTimeMs"`
	Rows            int64   `json:"rows"`
}

type WaitEvent struct {
	WaitEventType string `json:"waitEventType"`
	WaitEvent     string `json:"waitEvent"`
	Count         int    `json:"count"`
}

// --- Alerts ---

type Alert struct {
	ID        string    `json:"id"`
	ProjectID string    `json:"projectId"`
	Severity  string    `json:"severity"` // WARNING, CRITICAL
	Message   string    `json:"message"`
	Metric    string    `json:"metric,omitempty"`
	Value     *float64  `json:"value,omitempty"`
	Threshold *float64  `json:"threshold,omitempty"`
	Timestamp *FlexTime `json:"timestamp"`
	Resolved  bool      `json:"resolved"`
	// ResolvedAt is when the alert closed; nil while it is open, and for alerts that closed before it was kept.
	ResolvedAt *FlexTime `json:"resolvedAt,omitempty"`
	// ProjectName is the database's display name, filled in when a project's alerts are read, never stored.
	ProjectName string `json:"projectName,omitempty"`
}

// --- Audit ---

type AuditConfig struct {
	Enabled bool `json:"enabled"`
	// Status is "enabled", "pending" (pgaudit is preloaded, the extension is not created yet) or "disabled".
	Status   string            `json:"status,omitempty"`
	LogLevel string            `json:"logLevel,omitempty"`
	Settings map[string]string `json:"settings,omitempty"`
}

// --- Snapshot ---

type SnapshotExportRequest struct {
	Format        string   `json:"format,omitempty"` // custom (default) or plain
	SchemaOnly    bool     `json:"schemaOnly"`
	DataOnly      bool     `json:"dataOnly"`
	Tables        []string `json:"tables,omitempty"`
	ExcludeTables []string `json:"excludeTables,omitempty"`
}

// --- Migration ---

type MigrationRecord struct {
	ID              string   `json:"id"`
	ProjectID       string   `json:"projectId"`
	Version         string   `json:"version,omitempty"`
	Name            string   `json:"name,omitempty"`
	Description     string   `json:"description,omitempty"`
	SQL             string   `json:"sql"`
	Status          string   `json:"status"`
	AppliedAt       *UTCTime `json:"appliedAt,omitempty"`
	ExecutionTimeMs int64    `json:"executionTimeMs"`
	ErrorMessage    string   `json:"errorMessage,omitempty"`
	Checksum        string   `json:"checksum,omitempty"`
	AppliedBy       string   `json:"appliedBy,omitempty"`
	Output          string   `json:"output,omitempty"`
	// Guide explains the failure when a lock timeout stopped the migration.
	Guide string `json:"guide,omitempty"`
	// Advice is what the checker read in the SQL before it ran: statements that
	// lock a table or break the application. SafeSQL is the script with the
	// safer version of each. Nothing is refused; the migration ran as written.
	Advice  []migrationcheck.Finding `json:"advice,omitempty"`
	SafeSQL string                   `json:"safeSql,omitempty"`
	// StartedAt is when a migration began; it is shown while the migration is RUNNING and after.
	StartedAt *UTCTime `json:"startedAt,omitempty"`
	// IdempotencyKey is the caller's own key for an unversioned run, so a retry attaches to it.
	IdempotencyKey string `json:"idempotencyKey,omitempty"`
	// HeartbeatAt, Replica and Atomic are the service's own bookkeeping for a RUNNING migration: who owns it,
	// when it last proved it is alive, and whether a database kill rolls it back. Public leaves them out.
	HeartbeatAt *UTCTime `json:"heartbeatAt,omitempty"`
	Replica     string   `json:"replica,omitempty"`
	Atomic      bool     `json:"atomic,omitempty"`
	// SavesTransaction is a run that writes TransactionID before it sends COMMIT: without an id it never sent one.
	SavesTransaction bool `json:"savesTransaction,omitempty"`
	// OutcomeUnknown is a run whose COMMIT got no answer: its version is not run again by itself.
	OutcomeUnknown bool `json:"outcomeUnknown,omitempty"`
	// TransactionID and TransactionDatabase name the transaction of a run at or past COMMIT, so the database can
	// still be asked.
	TransactionID       string `json:"transactionId,omitempty"`
	TransactionDatabase string `json:"transactionDatabase,omitempty"`
}

// Public is the record as a customer sees it: without the service's own bookkeeping, and with a stored
// connection failure in our words.
func (r MigrationRecord) Public() MigrationRecord {
	r.HeartbeatAt, r.Replica, r.Atomic, r.OutcomeUnknown = nil, "", false, false
	r.SavesTransaction = false
	r.TransactionID, r.TransactionDatabase = "", ""
	r.ErrorMessage, r.Output = MigrationFailureText(r.ErrorMessage), MigrationFailureText(r.Output)
	return r
}

type MigrationRequest struct {
	Version     string `json:"version,omitempty"`
	Name        string `json:"name,omitempty"`
	Description string `json:"description,omitempty"`
	SQL         string `json:"sql"`
	// AppliedBy is the caller, set by the handler from the session, never read from the body.
	AppliedBy string `json:"-"`
	// Async asks for the RUNNING answer at once instead of waiting for a short migration to finish.
	// IdempotencyKey is the caller's key for an unversioned migration. Both come from request headers.
	Async          bool   `json:"-"`
	IdempotencyKey string `json:"-"`
}

// Migration plan states: where a versioned migration stands against the project's history.
const (
	MigrationPending = "pending"
	MigrationApplied = "applied"
	MigrationDrifted = "drifted"
	// MigrationOutcomeUnknown is a version whose run may or may not have committed.
	MigrationOutcomeUnknown = "outcome unknown"
)

// MigrationPlanItem is one candidate migration read against the history. Nothing ran: Advice is what the
// checker reads in a pending one, and a drifted one holds the checksum it was applied with.
type MigrationPlanItem struct {
	Version         string                   `json:"version"`
	Name            string                   `json:"name,omitempty"`
	Checksum        string                   `json:"checksum"`
	State           string                   `json:"state"`
	AppliedChecksum string                   `json:"appliedChecksum,omitempty"`
	AppliedAt       *UTCTime                 `json:"appliedAt,omitempty"`
	Advice          []migrationcheck.Finding `json:"advice,omitempty"`
	SafeSQL         string                   `json:"safeSql,omitempty"`
}

// --- Setup ---

type OperatorInstallRequest struct {
	DBType DatabaseType `json:"databaseType"`
}

// OperatorStatus is the control plane's internal view of which database
// operators the cluster runs. It never leaves the process: the wire shape is
// SetupStatusResponse.
type OperatorStatus struct {
	PostgreSQL bool `json:"postgresql"`
	MySQL      bool `json:"mysql"`
}

// SetupStatusResponse is what the unauthenticated GET /api/setup/status
// answers: one bit, because the installer polls it before any credential
// exists and an anonymous caller must learn nothing else about the cluster.
type SetupStatusResponse struct {
	Complete bool `json:"complete"`
}

// --- Cost ---

type CostEstimation struct {
	Tier           TierType           `json:"tier"`
	MonthlyCostUSD float64            `json:"monthlyCostUsd"`
	Breakdown      map[string]float64 `json:"breakdown"`
}

// --- Parameter Group ---

type ParameterGroupRequest struct {
	Name        string            `json:"name"`
	Description string            `json:"description,omitempty"`
	Parameters  map[string]string `json:"parameters"`
}
