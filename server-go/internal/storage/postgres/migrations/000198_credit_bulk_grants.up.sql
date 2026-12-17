-- Bulk credit grants (EXC-1006). A campaign grants one amount to many orgs, once each.
-- A grant to an org whose owner has not accepted the credit terms is recorded as pending
-- and lands in the ledger when the owner accepts. No foreign keys, like the ledger itself.

CREATE TABLE IF NOT EXISTS credit_bulk_campaigns (
    campaign      TEXT PRIMARY KEY CHECK (campaign ~ '^[A-Za-z0-9][A-Za-z0-9._:-]{2,63}$'),
    amount_micros BIGINT NOT NULL CHECK (amount_micros > 0),
    reason        TEXT NOT NULL CHECK (reason <> ''),
    filter        JSONB NOT NULL DEFAULT '{}'::jsonb,
    created_by    TEXT NOT NULL CHECK (created_by <> ''),
    created_at    TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE IF NOT EXISTS credit_bulk_grants (
    campaign      TEXT NOT NULL,
    org_id        TEXT NOT NULL,
    user_id       TEXT NOT NULL,
    amount_micros BIGINT NOT NULL CHECK (amount_micros > 0),
    status        TEXT NOT NULL CHECK (status IN ('pending', 'applied')),
    entry_id      BIGINT,
    created_at    TIMESTAMPTZ NOT NULL DEFAULT now(),
    applied_at    TIMESTAMPTZ,
    CONSTRAINT credit_bulk_grants_campaign_org_key UNIQUE (campaign, org_id),
    CHECK ((status = 'applied') = (entry_id IS NOT NULL))
);
CREATE INDEX IF NOT EXISTS idx_credit_bulk_grants_pending ON credit_bulk_grants (user_id) WHERE status = 'pending';
CREATE INDEX IF NOT EXISTS idx_credit_bulk_grants_org ON credit_bulk_grants (org_id);
