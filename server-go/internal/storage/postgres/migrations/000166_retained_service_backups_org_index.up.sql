-- EXC-944: an org lists its held backups newest deletion first (idx by org, then deleted_at)
-- old-binary-safe: an index on a table only this release reads
CREATE INDEX IF NOT EXISTS idx_retained_service_backups_org ON retained_service_backups (org_id, deleted_at DESC);
