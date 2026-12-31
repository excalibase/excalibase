DELETE FROM due_work WHERE kind NOT IN ('function_tasks', 'function_cron', 'backup');
ALTER TABLE due_work DROP CONSTRAINT IF EXISTS due_work_kind_check;
ALTER TABLE due_work ADD CONSTRAINT due_work_kind_check CHECK (kind IN ('function_tasks', 'function_cron', 'backup'));
