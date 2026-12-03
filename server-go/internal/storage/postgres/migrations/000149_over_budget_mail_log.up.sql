-- When an org was last mailed that its plan budget stopped a step (EXC-901). One row per org, so a
-- restart cannot send a second mail the same day.
CREATE TABLE IF NOT EXISTS over_budget_mail_log (
    org_id  TEXT        PRIMARY KEY REFERENCES orgs (id) ON DELETE CASCADE,
    sent_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
