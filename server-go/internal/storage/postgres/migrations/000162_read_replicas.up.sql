-- EXC-956: a read replica is its own database row that streams from a source project.
-- Both columns stay nullable/defaulted so an older pod that inserts without them keeps working;
-- the pairing of kind and source is checked by the server (ValidateReplicaKind), because a CHECK
-- on a new column is a contract step for a later release.
ALTER TABLE database_instances ADD COLUMN kind TEXT NOT NULL DEFAULT 'PRIMARY';
ALTER TABLE database_instances ADD COLUMN source_project_id TEXT NULL;
CREATE INDEX database_instances_source_project_idx ON database_instances (source_project_id) WHERE source_project_id IS NOT NULL;

-- Replicas a plan may run per source database; they take no project slot but count against the budget.
ALTER TABLE tier_configs ADD COLUMN max_replicas INTEGER NOT NULL DEFAULT 0;
-- old-binary-safe: only fills the column added above, which an older release never reads
UPDATE tier_configs SET max_replicas = 1 WHERE tier IN ('STANDARD', 'ENTERPRISE');
