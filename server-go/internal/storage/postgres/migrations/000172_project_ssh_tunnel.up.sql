-- A project's own choice about SSH tunnels (EXC-966). No row, or a bare row,
-- is off: turning the platform flag on opens no database until a project's
-- admin turns its switch on. tunnel_ignores_allow_list lets tunnels through
-- from addresses outside the database allow-list; it exists only on a switch
-- that is on. Additive and unread while the sshbastion flag is off.
CREATE TABLE IF NOT EXISTS project_ssh_tunnel (
    project_id                TEXT PRIMARY KEY,
    enabled                   BOOLEAN     NOT NULL DEFAULT FALSE,
    tunnel_ignores_allow_list BOOLEAN     NOT NULL DEFAULT FALSE,
    updated_by                TEXT        NOT NULL DEFAULT '',
    updated_at                TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    CONSTRAINT project_ssh_tunnel_project CHECK (project_id <> ''),
    CONSTRAINT project_ssh_tunnel_exception_needs_on CHECK (enabled OR NOT tunnel_ignores_allow_list)
);
