-- Verification and password-reset mails sent for projects, one row each, kept
-- a day so the daily limits on the shared sender can be counted. Rows stay
-- when their project is deleted: the organisation's count includes them.
-- Additive.
CREATE TABLE IF NOT EXISTS confirm_mail_sends (
    id         BIGSERIAL PRIMARY KEY,
    project_id TEXT NOT NULL,
    org_id     TEXT NOT NULL DEFAULT '',
    kind       TEXT NOT NULL CHECK (kind IN ('verify', 'reset')),
    paid       BOOLEAN NOT NULL DEFAULT false,
    sent_at    TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
CREATE INDEX IF NOT EXISTS idx_confirm_mail_sends_kind_project ON confirm_mail_sends (kind, project_id);
CREATE INDEX IF NOT EXISTS idx_confirm_mail_sends_kind_org ON confirm_mail_sends (kind, org_id);
CREATE INDEX IF NOT EXISTS idx_confirm_mail_sends_sent_at ON confirm_mail_sends (sent_at);
