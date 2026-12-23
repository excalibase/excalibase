-- How often a run was restarted (EXC-296).
-- old-binary-safe: a new column with a default, which no earlier release reads or writes
ALTER TABLE workflow_executions ADD COLUMN IF NOT EXISTS restart_count INT NOT NULL DEFAULT 0;
