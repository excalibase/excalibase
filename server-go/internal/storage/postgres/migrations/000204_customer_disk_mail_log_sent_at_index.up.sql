-- EXC-1067: the mail log is pruned by age once an hour (DELETE ... WHERE sent_at < ...); without an index
-- each prune reads the whole table. The table holds one row per mailed notice and per claimed mail, so it is
-- small today and this is for the day it is not. A plain CREATE INDEX is safe here: the table is only ever
-- written by the mail pass of the one leading replica.
CREATE INDEX IF NOT EXISTS idx_customer_disk_mail_log_sent_at ON customer_disk_mail_log (sent_at);
