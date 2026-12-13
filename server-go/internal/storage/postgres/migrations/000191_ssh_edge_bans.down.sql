DROP INDEX IF EXISTS idx_ssh_tunnel_sessions_client_opened;
DROP TABLE IF EXISTS ssh_key_suspensions;
DROP TABLE IF EXISTS ssh_edge_failures;
DROP TRIGGER IF EXISTS ssh_edge_bans_change_stamp ON ssh_edge_bans;
DROP FUNCTION IF EXISTS ssh_edge_bans_stamp_change();
DROP TABLE IF EXISTS ssh_edge_bans;
