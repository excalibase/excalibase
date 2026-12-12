-- EXC-966: the SSH bastion keeps a copy of the active keys and pulls what changed with an xid8
-- watermark. Every insert and every change of a key row stamps it with the writing transaction's id;
-- a pull serves the committed rows stamped from its cursor on, but moves the cursor only to the
-- snapshot's xmin, below which every transaction has ended, so a key whose transaction took its id
-- early but committed late is still served on a later pull. A revoked row stays and is the tombstone. The trigger sets the column on
-- every write, so an older binary that never names it still stamps its rows.
-- old-binary-safe: a transaction-local timeout for this file only; fails fast instead of queueing behind a long write
SET LOCAL lock_timeout = '10s';

-- old-binary-safe: a nullable column with no default, a catalog-only change the old binary never names
ALTER TABLE ssh_keys ADD COLUMN IF NOT EXISTS change_xid xid8;

-- old-binary-safe: a function only the new trigger calls; it only stamps the row being written
CREATE OR REPLACE FUNCTION ssh_keys_stamp_change() RETURNS TRIGGER AS $$
BEGIN
    NEW.change_xid := pg_current_xact_id();
    RETURN NEW;
END;
$$ LANGUAGE plpgsql;

-- old-binary-safe: drops only the trigger this file creates again, so a re-run is idempotent
DROP TRIGGER IF EXISTS ssh_keys_change_stamp ON ssh_keys;
-- old-binary-safe: a BEFORE trigger that only fills the new column; every insert and update the old binary makes still succeeds
CREATE TRIGGER ssh_keys_change_stamp BEFORE INSERT OR UPDATE ON ssh_keys
    FOR EACH ROW
    EXECUTE FUNCTION ssh_keys_stamp_change();

-- Rows written before this file get this transaction's id, so the first pull after it serves them.
-- old-binary-safe: a backfill of the new column only; the table is small (10 active keys a user) and the sshbastion flag is off
UPDATE ssh_keys SET change_xid = pg_current_xact_id() WHERE change_xid IS NULL;

-- Plain, not CONCURRENTLY: ssh_keys came with the sshbastion flag off and holds few rows.
-- old-binary-safe: a new index the old binary never uses, built on a small table
CREATE INDEX IF NOT EXISTS idx_ssh_keys_change_xid ON ssh_keys (change_xid);
