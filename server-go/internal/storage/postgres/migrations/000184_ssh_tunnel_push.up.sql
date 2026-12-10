-- EXC-966: a change a live SSH tunnel depends on is announced on one Postgres channel, so every
-- control-plane replica hears it and the bastion's long-poll closes the tunnel at once instead of at
-- the next 30 s recheck. The triggers carry no decision: they name what changed and the control plane
-- looks again from live state. They only call pg_notify, so an older binary writing these tables is
-- unaffected, and with no listener (the sshbastion flag off) a notify costs nothing.
-- old-binary-safe: a transaction-local timeout for this file only; fails fast instead of queueing behind a long write
SET LOCAL lock_timeout = '10s';

-- Every notification carries a number from this sequence, the same on every replica, so a long-poll
-- cursor stays valid when the poll lands on another replica.
-- old-binary-safe: a new sequence only the notify function draws from
CREATE SEQUENCE IF NOT EXISTS ssh_tunnel_event_seq;

-- The push query reads the recently closed rows through this index; open rows use the existing partial index.
-- Plain, not CONCURRENTLY: ssh_tunnel_sessions came with the sshbastion flag off, so it holds no live history yet.
-- old-binary-safe: a new index on a table no old binary reads, adding no lock the old release waits on beyond a short build
CREATE INDEX IF NOT EXISTS idx_ssh_tunnel_sessions_closed ON ssh_tunnel_sessions (closed_at) WHERE closed_at IS NOT NULL;

-- old-binary-safe: a function only the new triggers call; it only sends a notification
CREATE OR REPLACE FUNCTION ssh_tunnel_notify() RETURNS TRIGGER AS $$
DECLARE
    changed jsonb;
BEGIN
    IF TG_OP = 'DELETE' THEN
        changed := to_jsonb(OLD);
    ELSE
        changed := to_jsonb(NEW);
    END IF;
    PERFORM pg_notify('ssh_tunnel_events', jsonb_build_object('kind', TG_ARGV[0], 'subject', changed ->> TG_ARGV[1], 'seq', nextval('ssh_tunnel_event_seq'))::text);
    RETURN NULL;
END;
$$ LANGUAGE plpgsql;

-- A replica draws its own number for a resync or a late closure sent again. The number is announced
-- like a change, so every replica's cursor passes it in commit order and a poll carrying it to another
-- replica is measured against the same history.
-- old-binary-safe: a function only the new binary calls; it draws a number and only sends a notification
CREATE OR REPLACE FUNCTION ssh_tunnel_draw_seq() RETURNS bigint AS $$
DECLARE
    drawn bigint := nextval('ssh_tunnel_event_seq');
BEGIN
    PERFORM pg_notify('ssh_tunnel_events', jsonb_build_object('kind', 'number_drawn', 'seq', drawn)::text);
    RETURN drawn;
END;
$$ LANGUAGE plpgsql;

-- a revoke or a new expiry
-- old-binary-safe: drops only the trigger this file creates again, so a re-run is idempotent
DROP TRIGGER IF EXISTS ssh_tunnel_key_changed ON ssh_keys;
-- old-binary-safe: an AFTER trigger that only sends a notification, so the old release's writes to ssh_keys are unchanged
CREATE TRIGGER ssh_tunnel_key_changed AFTER UPDATE ON ssh_keys
    FOR EACH ROW WHEN (OLD.revoked_at IS DISTINCT FROM NEW.revoked_at OR OLD.expires_at IS DISTINCT FROM NEW.expires_at)
    EXECUTE FUNCTION ssh_tunnel_notify('key_revoked', 'id');

-- a deleted key
-- old-binary-safe: drops only the trigger this file creates again, so a re-run is idempotent
DROP TRIGGER IF EXISTS ssh_tunnel_key_deleted ON ssh_keys;
-- old-binary-safe: an AFTER trigger that only sends a notification, so the old release's writes to ssh_keys are unchanged
CREATE TRIGGER ssh_tunnel_key_deleted AFTER DELETE ON ssh_keys
    FOR EACH ROW
    EXECUTE FUNCTION ssh_tunnel_notify('key_revoked', 'id');

-- a removed member
-- old-binary-safe: drops only the trigger this file creates again, so a re-run is idempotent
DROP TRIGGER IF EXISTS ssh_tunnel_member_removed ON org_members;
-- old-binary-safe: an AFTER trigger that only sends a notification, so the old release's writes to org_members are unchanged
CREATE TRIGGER ssh_tunnel_member_removed AFTER DELETE ON org_members
    FOR EACH ROW
    EXECUTE FUNCTION ssh_tunnel_notify('member_removed', 'user_id');

-- a changed role
-- old-binary-safe: drops only the trigger this file creates again, so a re-run is idempotent
DROP TRIGGER IF EXISTS ssh_tunnel_member_role ON org_members;
-- old-binary-safe: an AFTER trigger that only sends a notification, so the old release's writes to org_members are unchanged
CREATE TRIGGER ssh_tunnel_member_role AFTER UPDATE ON org_members
    FOR EACH ROW WHEN (OLD.role IS DISTINCT FROM NEW.role)
    EXECUTE FUNCTION ssh_tunnel_notify('role_changed', 'user_id');

-- a suspended user
-- old-binary-safe: drops only the trigger this file creates again, so a re-run is idempotent
DROP TRIGGER IF EXISTS ssh_tunnel_user_suspended ON abuse_suspensions;
-- old-binary-safe: an AFTER trigger that only sends a notification, so the old release's writes to abuse_suspensions are unchanged
CREATE TRIGGER ssh_tunnel_user_suspended AFTER INSERT ON abuse_suspensions
    FOR EACH ROW
    EXECUTE FUNCTION ssh_tunnel_notify('user_suspended', 'user_id');

-- the suspension of the orgs the user owns
-- old-binary-safe: drops only the trigger this file creates again, so a re-run is idempotent
DROP TRIGGER IF EXISTS ssh_tunnel_org_suspended ON abuse_suspensions;
-- old-binary-safe: an AFTER trigger that only sends a notification, so the old release's writes to abuse_suspensions are unchanged
CREATE TRIGGER ssh_tunnel_org_suspended AFTER INSERT ON abuse_suspensions
    FOR EACH ROW
    EXECUTE FUNCTION ssh_tunnel_notify('org_suspended', 'user_id');

-- a deactivated user
-- old-binary-safe: drops only the trigger this file creates again, so a re-run is idempotent
DROP TRIGGER IF EXISTS ssh_tunnel_user_deactivated ON users;
-- old-binary-safe: an AFTER trigger that only sends a notification, so the old release's writes to users are unchanged
CREATE TRIGGER ssh_tunnel_user_deactivated AFTER UPDATE ON users
    FOR EACH ROW WHEN (OLD.active AND NOT NEW.active)
    EXECUTE FUNCTION ssh_tunnel_notify('user_suspended', 'id');

-- a deleted user
-- old-binary-safe: drops only the trigger this file creates again, so a re-run is idempotent
DROP TRIGGER IF EXISTS ssh_tunnel_user_deleted ON users;
-- old-binary-safe: an AFTER trigger that only sends a notification, so the old release's writes to users are unchanged
CREATE TRIGGER ssh_tunnel_user_deleted AFTER DELETE ON users
    FOR EACH ROW
    EXECUTE FUNCTION ssh_tunnel_notify('user_suspended', 'id');

-- the project's switch
-- old-binary-safe: drops only the trigger this file creates again, so a re-run is idempotent
DROP TRIGGER IF EXISTS ssh_tunnel_switch_changed ON project_ssh_tunnel;
-- old-binary-safe: an AFTER trigger that only sends a notification, so the old release's writes to project_ssh_tunnel are unchanged
CREATE TRIGGER ssh_tunnel_switch_changed AFTER INSERT OR UPDATE OR DELETE ON project_ssh_tunnel
    FOR EACH ROW
    EXECUTE FUNCTION ssh_tunnel_notify('switch_changed', 'project_id');

-- the project's allow-list
-- old-binary-safe: drops only the trigger this file creates again, so a re-run is idempotent
DROP TRIGGER IF EXISTS ssh_tunnel_allow_list_changed ON database_endpoint_allowed_sources;
-- old-binary-safe: an AFTER trigger that only sends a notification, so the old release's writes to database_endpoint_allowed_sources are unchanged
CREATE TRIGGER ssh_tunnel_allow_list_changed AFTER INSERT OR UPDATE OR DELETE ON database_endpoint_allowed_sources
    FOR EACH ROW
    EXECUTE FUNCTION ssh_tunnel_notify('allow_list_changed', 'project_id');

-- a project paused, resumed or on its way out
-- old-binary-safe: drops only the trigger this file creates again, so a re-run is idempotent
DROP TRIGGER IF EXISTS ssh_tunnel_project_status ON database_instances;
-- old-binary-safe: an AFTER trigger that only sends a notification, so the old release's writes to database_instances are unchanged
CREATE TRIGGER ssh_tunnel_project_status AFTER UPDATE ON database_instances
    FOR EACH ROW WHEN (OLD.status IS DISTINCT FROM NEW.status)
    EXECUTE FUNCTION ssh_tunnel_notify('project_changed', 'project_id');

-- a deleted project
-- old-binary-safe: drops only the trigger this file creates again, so a re-run is idempotent
DROP TRIGGER IF EXISTS ssh_tunnel_project_deleted ON database_instances;
-- old-binary-safe: an AFTER trigger that only sends a notification, so the old release's writes to database_instances are unchanged
CREATE TRIGGER ssh_tunnel_project_deleted AFTER DELETE ON database_instances
    FOR EACH ROW
    EXECUTE FUNCTION ssh_tunnel_notify('project_changed', 'project_id');

-- a new ban on a client address, or a ban renewed with a new expiry; a hit counter moving sends nothing
-- old-binary-safe: drops only the trigger this file creates again, so a re-run is idempotent
DROP TRIGGER IF EXISTS ssh_tunnel_ban_added ON database_endpoint_bans;
-- old-binary-safe: an AFTER trigger that only sends a notification, so the old release's writes to database_endpoint_bans are unchanged
CREATE TRIGGER ssh_tunnel_ban_added AFTER INSERT ON database_endpoint_bans
    FOR EACH ROW
    EXECUTE FUNCTION ssh_tunnel_notify('ban_changed', 'project_id');

-- old-binary-safe: drops only the trigger this file creates again, so a re-run is idempotent
DROP TRIGGER IF EXISTS ssh_tunnel_ban_renewed ON database_endpoint_bans;
-- old-binary-safe: an AFTER trigger that only sends a notification, so the old release's writes to database_endpoint_bans are unchanged
CREATE TRIGGER ssh_tunnel_ban_renewed AFTER UPDATE ON database_endpoint_bans
    FOR EACH ROW WHEN (OLD.expires_at IS DISTINCT FROM NEW.expires_at)
    EXECUTE FUNCTION ssh_tunnel_notify('ban_changed', 'project_id');
