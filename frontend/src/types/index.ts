// Use const objects instead of enums for erasableSyntaxOnly compatibility
export const DatabaseType = {
  POSTGRESQL: 'POSTGRESQL',
  MYSQL: 'MYSQL'
} as const;

export type DatabaseType = typeof DatabaseType[keyof typeof DatabaseType];

export const TierType = {
  FREE: 'FREE',
  STANDARD: 'STANDARD',
  ENTERPRISE: 'ENTERPRISE'
} as const;

export type TierType = typeof TierType[keyof typeof TierType];

export const ProvisioningStage = {
  VALIDATING: 'VALIDATING',
  NAMESPACE_CREATION: 'NAMESPACE_CREATION',
  CRD_DEPLOYMENT: 'CRD_DEPLOYMENT',
  WAITING_FOR_READY: 'WAITING_FOR_READY',
  CREDENTIAL_GENERATION: 'CREDENTIAL_GENERATION',
  BACKUP_CONFIGURATION: 'BACKUP_CONFIGURATION',
  METRICS_SETUP: 'METRICS_SETUP',
  WATCHER_DEPLOYMENT: 'WATCHER_DEPLOYMENT',
  ROLE_CREATION: 'ROLE_CREATION',
  COMPLETED: 'COMPLETED',
  FAILED: 'FAILED'
} as const;

export type ProvisioningStage = typeof ProvisioningStage[keyof typeof ProvisioningStage];

export interface PostgresSettings {
  databaseType: typeof DatabaseType.POSTGRESQL;
  // The PostgreSQL major, in the catalogue's spelling. Required: the API has
  // no default and refuses a request that names none.
  postgresVersion: string;
  // Asks for an image carrying the DocumentDB extension. Create-time only —
  // the image a cluster runs is fixed when it is provisioned.
  documentDb?: boolean;
  // The owner password the customer chose; absent asks for a generated one.
  password?: string;
  // How many copies run; absent is one (EXC-952).
  copies?: number;
  // Sleeps when idle (true) or always-on (false); absent takes the plan's default (EXC-996).
  serverless?: boolean;
  // The database's name inside its project: required once the project holds a database (EXC-946).
  projectName?: string;
}

// A MySQL project (ADR 0041) names a version from the MySQL catalogue.
export interface MySQLSettings {
  databaseType: typeof DatabaseType.MYSQL;
  mysqlVersion: string;
  password?: string;
  copies?: number;
  projectName?: string;
}

export type DatabaseSettings = PostgresSettings | MySQLSettings;

// A project is created either with its database or without one
// (noDatabase), in which case it names no database settings at all.
export type ProvisioningRequest =
  | ({ projectName: string; orgId: string; noDatabase?: false } & DatabaseSettings)
  | { projectName: string; orgId: string; noDatabase: true };

export type DatabaseState = 'DOWN' | 'UNKNOWN';

export interface DatabaseInstance {
  id: number;
  projectId: string;
  // READ_REPLICA for a replica of another database; absent for a primary.
  kind?: string;
  projectName?: string;
  orgId: string;
  databaseType: DatabaseType;
  tier: TierType;
  // The PostgreSQL major this project's data lives on, in the catalogue's
  // spelling. Absent on projects created before the major was recorded.
  postgresVersion?: string;
  // The MySQL version a MySQL project runs ("8.4.10").
  mysqlVersion?: string;
  // Whether this project was created with the DocumentDB extension.
  documentDb?: boolean;
  // True for a project created without a database (only containers,
  // functions and storage); a database can be added later.
  noDatabase?: boolean;
  // Whether this caller may add a database now. Decided by the server
  // (Admin and up, on a running project without one).
  canAddDatabase?: boolean;
  // Platform admins only; a customer's project answer carries neither (EXC-759).
  namespace?: string;
  host?: string;
  port: number;
  databaseName: string;
  username: string;
  status: string;
  currentStage: ProvisioningStage;
  currentStep?: string;
  failureReason?: string;
  // The plain class of the failure (EXC-869). A customer gets this in place of failureReason and rollbackLog.
  failureKind?: string;
  // The failure when it is one of the server's own sentences, which a customer may read as it is.
  failureMessage?: string;
  // Set when a resume would act on a project that is not simply paused.
  canResume?: boolean;
  // The backups restores took of a stopped project's database before replacing it.
  savedCopies?: { backupId: string; writtenUntil: string }[];
  // MySQL scheduled events that are off since the last restore.
  eventsToCheck?: { name: string; definer: string; switchOn?: string; runsAtOnce?: boolean }[];
  // A teardown that stopped: the step it stopped at and why.
  deletionStep?: string;
  deletionError?: string;
  // The project's other database that a due deletion waits for: the database the project's apps share is deleted last.
  deletionHeldBy?: string;
  failureStage?: ProvisioningStage;
  failureStep?: string;
  rollbackLog?: string;
  backupEnabled: boolean;
  // The disk the project has now, as a quantity ("5Gi"); absent on older rows.
  storageSize?: string;
  // Set on a project made as a copy of another: the source and the backup it came from.
  restoredFromProjectId?: string;
  restoredFromBackupId?: string;
  // On for every new project; only an org Owner may turn it off.
  deletionProtection?: boolean;
  // Set while the project is PENDING_DELETION: when it is permanently deleted.
  deletionScheduledAt?: string;
  deletionDueAt?: string;
  // Set while no copy of the database is up, or none can be read; the status still reads what it was
  // asked to be (EXC-1202).
  databaseState?: DatabaseState;
  backupSchedule?: string;
  backupRetentionDays?: number;
  metricsEndpoint?: string;
  createdAt: string;
  updatedAt: string;
  lastHealthCheck?: string;
  grafanaDashboardUrl?: string;
  // Pause-related (set when project is PAUSED or has been tracked)
  deploymentMode?: 'k8s' | 'docker';
  lastActiveAt?: string;
  pauseReason?: 'idle' | 'idle_7d' | 'manual' | 'tier_limit' | 'credits' | 'deletion' | 'left_to_customer' | '';
  // The backup the pause took, while the server still records it.
  pauseBackupId?: string;
  // Last successful project-scoped call seen by the platform (project_activity); absent when never seen.
  lastSeenAt?: string;
  // Set while an idle-pause warning is outstanding (cleared by fresh activity).
  idleWarnedAt?: string;
}

export type StaleReplicaReason = 'read_failed' | 'refile_failed' | 'replay_timeout';

export interface StaleReplica {
  replicaId: string;
  reason: StaleReplicaReason;
}

export interface CredentialsResponse {
  projectId: string;
  host?: string;
  readOnlyHost?: string;
  port: number;
  databaseName: string;
  username: string;
  sslMode?: string;
  // The control plane serves this as `connectionUrl`; `connectionString` was
  // never a field it sent.
  connectionUrl: string;
  // 'mysql' on a MySQL project (ADR 0041), absent on Postgres; jdbcUrl is its
  // Connector/J URL, credentials passed separately.
  engine?: 'mysql';
  jdbcUrl?: string;
  // The SELECT-only login the read address names (EXC-675), when the project has one.
  readerUsername?: string;
  // Read replicas whose saved read-only login a rotation could not bring up to date (EXC-956), each with a
  // fixed reason: they keep the old password until a later rotation saves it again. Absent when none.
  staleReplicas?: StaleReplica[];
  // Set instead when the replicas could not be listed, so nothing is known of them.
  replicasUnchecked?: boolean;
  // Database copies that were not ready when a reset changed the passwords: the reset worked, and their
  // sessions opened with the old password end as soon as each is ready. Absent when none.
  copiesCatchingUp?: number;
  // Set when the passwords changed but the primary or a ready copy could not end the old sessions.
  oldSessionsOpen?: boolean;
}

// A database password is in exactly two answers, shown once: creating (or
// adding) a database, and resetting the password. It is never stored here.
export type WithPassword<T> = T & { readonly password?: string };

// The read-only login's password is in the reset answer only, shown once, like the owner's.
export type RotatedCredentials = CredentialsResponse & { readonly password: string; readonly readerPassword?: string };

export interface BackupConfig {
  schedule: string;
  retention: number;
}

export interface BackupInfo {
  id: string;
  timestamp: string;
  sizeBytes?: number;
  status: string;
  type?: string;
  // Why a failed backup failed, as the engine reported it.
  error?: string;
  // A copy a restore took; it is restored only when chosen.
  restoreCopy?: 'BEFORE_RESTORE' | 'DURING_RESTORE_CHECK';
}

export interface PodMetrics {
  name: string;
  role: 'primary' | 'replica';
  cpuCores: number;
  cpuLimitCores: number;
  memoryMB: number;
  memoryLimitMB: number;
}

export interface DatabaseMetrics {
  projectId: string;
  timestamp: string;
  status: string;
  healthStatus: string; // HEALTHY, DEGRADED, DOWN
  metricsAvailable: boolean;
  unavailableReason: string | null;

  // Resource usage (from metrics-server)
  cpuUsagePercent: number | null;
  memoryUsagePercent: number | null;
  diskUsagePercent: number | null;
  cpuUsageCores: number | null;
  memoryUsageMB: number | null;
  diskUsageGB: number | null;

  // Resource limits (from tier config)
  cpuLimitCores: number | null;
  memoryLimitMB: number | null;
  storageLimit: string | null;
  instanceCount: number | null;

  // Database metrics (from CNPG port 9187)
  activeConnections: number | null;
  idleConnections: number | null;
  maxConnections: number | null;
  // Why the connection figures are null: the database could not be asked, as when it is out of free connections.
  connectionsUnavailableReason?: string | null;
  queriesPerSecond: number | null;
  averageQueryLatencyMs: number | null;
  slowQueryCount: number | null;
  databaseSizeGB: number | null;
  // Exact; a DocumentDB project counts its documents too.
  databaseSizeBytes?: number | null;

  // Backup info
  lastBackupTime?: string;
  nextBackupTime?: string;

  // Per-pod breakdown (from metrics-server)
  pods?: PodMetrics[];
}

export interface MetricsHistory {
  projectId: string;
  metrics: DatabaseMetrics[];
  totalPoints: number;
}

// Major version upgrade (EXC-668): GET/POST /provision/{id}/major-upgrade.
export type MajorUpgradeStatus = 'RUNNING' | 'COMPLETED' | 'ROLLED_BACK' | 'FAILED';

export type MajorUpgradeStep =
  | 'UPGRADE_CHECKING'
  | 'UPGRADE_BACKUP'
  | 'UPGRADE_CONVERTING'
  | 'UPGRADE_STARTING'
  | 'UPGRADE_FINISHING'
  | 'UPGRADE_ROLLING_BACK'
  | 'UPGRADE_WAITING';

export interface MajorUpgradeRun {
  id: string;
  projectId: string;
  engine: string;
  fromVersion: string;
  toVersion: string;
  status: MajorUpgradeStatus;
  step?: MajorUpgradeStep;
  safetyBackupId?: string;
  converted: boolean;
  error?: string;
  warnings?: string[];
  startedAt: string;
  writesStoppedAt?: string;
  convertedAt?: string;
  finishedAt?: string;
}

export interface MajorUpgradeInfo {
  engine: 'POSTGRESQL' | 'MYSQL';
  deploymentMode: 'k8s' | 'docker';
  currentVersion: string;
  targets: string[];
  supported: boolean;
  reason?: string;
  blockers: string[];
  downtime?: string;
  notice?: string;
  latest: MajorUpgradeRun | null;
}
