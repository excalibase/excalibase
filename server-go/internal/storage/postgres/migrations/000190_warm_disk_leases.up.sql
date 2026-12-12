-- EXC-994: one writer at a time per sleeping database disk, with a fencing token that only rises.
-- old-binary-safe: a new table the previous release never reads or writes
CREATE TABLE IF NOT EXISTS warm_disk_leases (
    disk       TEXT PRIMARY KEY,
    holder     TEXT NOT NULL,
    token      BIGINT NOT NULL,
    expires_at TIMESTAMPTZ NOT NULL,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
