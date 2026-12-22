-- Which customer disk and upload notices have been mailed (EXC-1060). The notice itself is an alert row;
-- this says its mail is done, so a restart or a new leader sends what was not sent and never what was.
CREATE TABLE IF NOT EXISTS customer_disk_mail_log (
    alert_id TEXT        PRIMARY KEY,
    sent_at  TIMESTAMPTZ NOT NULL DEFAULT now()
);
