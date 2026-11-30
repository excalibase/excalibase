-- Monthly egress caps (EXC-844): an owner whose apps passed the plan's monthly
-- outbound allowance in a calendar month (UTC) has every project's apps
-- throttled until the month ends. One row per owner and month, so deleting and
-- recreating a project gives no fresh allowance. Nothing references an org,
-- a project or a user: the record outlives them, like the meter's own rows.
CREATE TABLE IF NOT EXISTS egress_caps (
    owner_id TEXT NOT NULL,
    month DATE NOT NULL,
    -- The owner's first project, named for people reading the review row.
    project_id TEXT NOT NULL DEFAULT '',
    project_name TEXT NOT NULL DEFAULT '',
    org_id TEXT NOT NULL DEFAULT '',
    tier TEXT NOT NULL DEFAULT '',
    tx_bytes BIGINT NOT NULL,
    cap_bytes BIGINT NOT NULL,
    throttle_bps BIGINT NOT NULL,
    capped_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    -- Set once the owner has been mailed.
    notified_at TIMESTAMPTZ,
    notice_attempts INTEGER NOT NULL DEFAULT 0,
    last_notice_attempt TIMESTAMPTZ,
    -- No further mail tries: out of attempts, or the owner has no address.
    notice_given_up BOOLEAN NOT NULL DEFAULT FALSE,
    PRIMARY KEY (owner_id, month)
);

CREATE INDEX IF NOT EXISTS idx_egress_caps_month ON egress_caps(month);
