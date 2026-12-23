-- One request at a time works on a resumable upload, on whichever replica it arrives. A lease is a row
-- with a deadline, so a long upload request holds no database connection.
-- old-binary-safe: a new table the previous release never reads or writes
CREATE TABLE IF NOT EXISTS storage_upload_leases (
    upload_key TEXT PRIMARY KEY,
    holder     TEXT NOT NULL,
    expires_at TIMESTAMPTZ NOT NULL
);
