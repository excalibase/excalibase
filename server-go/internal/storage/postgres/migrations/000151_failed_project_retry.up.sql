-- Retrying a failed project (EXC-762). retry_attempts is the durable count behind
-- the cap of three attempts an hour: it lives in the platform database, so a
-- restart or a second replica does not reset it. project_audit is the first
-- record of customer actions on a project; rows are only ever appended.
--
-- Two new tables nothing else reads, so a release that predates them runs unchanged.
CREATE TABLE IF NOT EXISTS retry_attempts (
    id           BIGSERIAL PRIMARY KEY,
    project_id   TEXT NOT NULL,
    attempted_at TIMESTAMPTZ NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_retry_attempts_project ON retry_attempts (project_id, attempted_at DESC);

CREATE TABLE IF NOT EXISTS project_audit (
    id            BIGSERIAL PRIMARY KEY,
    project_id    TEXT NOT NULL,
    org_id        TEXT NOT NULL,
    actor_user_id TEXT NOT NULL,
    action        TEXT NOT NULL,
    outcome       TEXT NOT NULL DEFAULT '',
    detail_kind   TEXT NOT NULL DEFAULT '',
    at            TIMESTAMPTZ NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_project_audit_project ON project_audit (project_id, at, id);
