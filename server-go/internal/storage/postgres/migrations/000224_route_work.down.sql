-- route_number and route_noted stay: the note outside this database stays too, and without them the next release would take
-- this database for a restored one and stop the queue.
DELETE FROM due_work WHERE kind = 'project';
ALTER TABLE due_work DROP COLUMN IF EXISTS route, DROP COLUMN IF EXISTS org_id, DROP COLUMN IF EXISTS steps, DROP COLUMN IF EXISTS done,
    DROP COLUMN IF EXISTS undoing, DROP COLUMN IF EXISTS failures, DROP COLUMN IF EXISTS looks, DROP COLUMN IF EXISTS hung, DROP COLUMN IF EXISTS moved_at,
    DROP COLUMN IF EXISTS data, DROP COLUMN IF EXISTS begun_at, DROP COLUMN IF EXISTS number, DROP COLUMN IF EXISTS on_hold;
