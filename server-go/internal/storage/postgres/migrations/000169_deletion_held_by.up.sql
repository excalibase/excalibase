-- EXC-946: the sibling that keeps a scheduled database's due deletion from starting.
ALTER TABLE database_instances ADD COLUMN IF NOT EXISTS deletion_held_by TEXT NOT NULL DEFAULT '';
