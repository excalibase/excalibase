-- EXC-966: bans on the SSH bastion's shared port after failed logins. Every tunnel shares one port,
-- so a ban names a source address (an IPv4 address, an IPv6 /64), not a project. The bastion keeps a
-- pulled copy and drops a banned address before the handshake. A ban is never deleted to lift it: its
-- expiry moves, so the change reaches the bastion like any other. ban_seconds is the last ban's length,
-- doubled on a repeat while the row is kept (14 days after it ends). Read only while sshbastion is on.
-- old-binary-safe: a transaction-local timeout for this file only; fails fast instead of queueing behind a long write
SET LOCAL lock_timeout = '10s';

-- old-binary-safe: a new table the old binary never names
CREATE TABLE IF NOT EXISTS ssh_edge_bans (
    cidr        TEXT PRIMARY KEY,
    reason      TEXT        NOT NULL,
    origin      TEXT        NOT NULL,
    note        TEXT        NOT NULL DEFAULT '',
    created_by  TEXT        NOT NULL,
    created_at  TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    expires_at  TIMESTAMPTZ NOT NULL,
    ban_seconds INTEGER     NOT NULL,
    hits        BIGINT      NOT NULL DEFAULT 0,
    change_xid  xid8,
    CONSTRAINT ssh_edge_bans_reason CHECK (reason IN ('failed_logins', 'manual')),
    CONSTRAINT ssh_edge_bans_origin CHECK (origin IN ('admin', 'auto')),
    CONSTRAINT ssh_edge_bans_length CHECK (ban_seconds > 0)
);

-- old-binary-safe: a new index on the new table, used by the purge
CREATE INDEX IF NOT EXISTS idx_ssh_edge_bans_expires ON ssh_edge_bans (expires_at);
-- old-binary-safe: a new index on the new table, used by the deny-list pull
CREATE INDEX IF NOT EXISTS idx_ssh_edge_bans_change_xid ON ssh_edge_bans (change_xid);

-- old-binary-safe: a function only the new trigger calls; it only stamps the row being written
CREATE OR REPLACE FUNCTION ssh_edge_bans_stamp_change() RETURNS TRIGGER AS $$
BEGIN
    NEW.change_xid := pg_current_xact_id();
    RETURN NEW;
END;
$$ LANGUAGE plpgsql;

-- old-binary-safe: drops only the trigger this file creates again, so a re-run is idempotent
DROP TRIGGER IF EXISTS ssh_edge_bans_change_stamp ON ssh_edge_bans;
-- old-binary-safe: a BEFORE trigger on the new table that only fills its change column
CREATE TRIGGER ssh_edge_bans_change_stamp BEFORE INSERT OR UPDATE ON ssh_edge_bans
    FOR EACH ROW
    EXECUTE FUNCTION ssh_edge_bans_stamp_change();

-- Failed logins per source network per minute, summed by every control-plane replica, so a ban
-- does not depend on which replica a report reached. Kept one hour; bounded by the bastion's
-- accept limits, not by the per-minute cap on ssh_auth_events, so a flood is still counted.
-- old-binary-safe: a new table the old binary never names
CREATE TABLE IF NOT EXISTS ssh_edge_failures (
    network  TEXT        NOT NULL,
    minute   TIMESTAMPTZ NOT NULL,
    failures BIGINT      NOT NULL,
    PRIMARY KEY (network, minute),
    CONSTRAINT ssh_edge_failures_count CHECK (failures > 0)
);

-- old-binary-safe: a new index on the new table, used by the purge
CREATE INDEX IF NOT EXISTS idx_ssh_edge_failures_minute ON ssh_edge_failures (minute);

-- Keys a bastion replica suspended for churn, so every replica refuses them until the suspension ends.
-- Read on each tunnel open only while sshbastion is on; ended rows are purged.
-- old-binary-safe: a new table the old binary never names
CREATE TABLE IF NOT EXISTS ssh_key_suspensions (
    key_id          TEXT PRIMARY KEY,
    suspended_until TIMESTAMPTZ NOT NULL
);

-- old-binary-safe: a new index on the new table, used by the purge
CREATE INDEX IF NOT EXISTS idx_ssh_key_suspensions_until ON ssh_key_suspensions (suspended_until);

-- The exemption and the guard read recent logins by source network. The index is on the address as
-- inet, so a range like 2001:db8::/64 is an index range (<<= on a btree). Every client_ip is written
-- only after it parsed as an address. Plain, not CONCURRENTLY: ssh_tunnel_sessions came with the
-- sshbastion flag off and holds few rows.
-- old-binary-safe: a new index the old binary never uses, built on a small table
CREATE INDEX IF NOT EXISTS idx_ssh_tunnel_sessions_client_opened ON ssh_tunnel_sessions ((client_ip::inet), opened_at);
