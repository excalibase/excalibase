-- EXC-952: how many copies a database runs is the database's own choice, not its plan's.
-- copies stays nullable in this release: an older pod that inserts a row without it keeps
-- working, and the server fills a NULL once from the live cluster (never from the plan).
-- The row holds what runs (an Enterprise database ran 5 before this); the range is checked by the
-- server (ValidCopies, MaxCopies), because a CHECK on a new column is a contract step for a later release.
-- The NOT NULL contract step is a later release that bumps the compatibility floor.
ALTER TABLE database_instances ADD COLUMN copies INTEGER NULL;

-- The most copies one database of a plan may run. Free runs one.
ALTER TABLE tier_configs ADD COLUMN max_copies INTEGER NOT NULL DEFAULT 1;
-- old-binary-safe: an older release never reads max_copies, so raising it changes nothing it does
UPDATE tier_configs SET max_copies = 3 WHERE tier IN ('STANDARD', 'ENTERPRISE');
