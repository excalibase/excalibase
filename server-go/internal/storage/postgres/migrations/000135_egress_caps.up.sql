-- Monthly egress caps (EXC-844): a project that passed its plan's monthly
-- outbound allowance in a calendar month (UTC) is throttled until the month
-- ends. One row per project and month. Nothing references a project, an org or
-- a user, so the record outlives a deleted project, like the meter's own rows.
CREATE TABLE IF NOT EXISTS egress_caps (
    project_id TEXT NOT NULL,
    month DATE NOT NULL,
    project_name TEXT NOT NULL DEFAULT '',
    owner_id TEXT NOT NULL,
    org_id TEXT NOT NULL DEFAULT '',
    tier TEXT NOT NULL DEFAULT '',
    tx_bytes BIGINT NOT NULL,
    cap_bytes BIGINT NOT NULL,
    throttle_bps BIGINT NOT NULL,
    capped_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    -- Set once the owner has been mailed; empty means the mail is still owed.
    notified_at TIMESTAMPTZ,
    PRIMARY KEY (project_id, month)
);

CREATE INDEX IF NOT EXISTS idx_egress_caps_month ON egress_caps(month);
