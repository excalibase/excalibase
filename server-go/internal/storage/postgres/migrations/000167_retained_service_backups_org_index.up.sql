-- EXC-944: an org lists its held backups newest deletion first (index by org, then deleted_at).
-- CONCURRENTLY: a plain build blocks writes to the table, and it needs a file of its own.
CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_retained_service_backups_org ON retained_service_backups (org_id, deleted_at DESC);
