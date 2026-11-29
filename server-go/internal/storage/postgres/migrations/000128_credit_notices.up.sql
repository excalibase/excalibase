-- The mails about credit running out (EXC-866 C.6). One row per event of one grace period, so a
-- restart or a retry never sends one twice; the recipients are fixed when the event is first seen.
-- No foreign keys, like the rest of the credit tables: a deleted org's rows are dropped by the sweep.
CREATE TABLE IF NOT EXISTS credit_notice_events (
    org_id      TEXT        NOT NULL,
    event       TEXT        NOT NULL CHECK (event IN ('grace_started', 'reminder', 'paused', 'resumed')),
    grace_start TIMESTAMPTZ NOT NULL,
    details     JSONB       NOT NULL DEFAULT '{}'::jsonb,
    created_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (org_id, event, grace_start)
);

-- status: pending (waiting for its turn or a retry), sending (a send began and has no outcome yet: a
-- crash leaves it here until AbandonUnknown settles it), sent, failed (out of attempts), skipped (stale).
CREATE TABLE IF NOT EXISTS credit_notice_deliveries (
    org_id          TEXT        NOT NULL,
    event           TEXT        NOT NULL,
    grace_start     TIMESTAMPTZ NOT NULL,
    recipient       TEXT        NOT NULL,
    status          TEXT        NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'sending', 'sent', 'failed', 'skipped')),
    attempts        INT         NOT NULL DEFAULT 0,
    next_attempt_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    -- requeued: a warning whose send had no outcome was put back once; a second such crash gives it up.
    requeued        BOOLEAN     NOT NULL DEFAULT false,
    last_error      TEXT        NOT NULL DEFAULT '',
    updated_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (org_id, event, grace_start, recipient),
    FOREIGN KEY (org_id, event, grace_start) REFERENCES credit_notice_events (org_id, event, grace_start) ON DELETE CASCADE
);
CREATE INDEX IF NOT EXISTS idx_credit_notice_deliveries_due ON credit_notice_deliveries (next_attempt_at) WHERE status = 'pending';
