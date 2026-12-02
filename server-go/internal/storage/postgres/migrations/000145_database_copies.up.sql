-- EXC-952: how many copies a database runs is the database's own choice, not its plan's.
-- copies stays nullable in this release: an older pod that inserts a row without it keeps
-- working, and the server fills a NULL once from the live cluster (never from the plan).
-- The row holds what runs, so it allows up to 5: an Enterprise database of the days before this ran 5.
-- The most one can CHOOSE is max_copies, at most 3.
-- The NOT NULL contract step is a later release that bumps the compatibility floor.
ALTER TABLE database_instances ADD COLUMN copies INTEGER NULL CHECK (copies BETWEEN 1 AND 5);

-- The most copies one database of a plan may run. Free runs one.
ALTER TABLE tier_configs ADD COLUMN max_copies INTEGER NOT NULL DEFAULT 1 CHECK (max_copies BETWEEN 1 AND 3);
UPDATE tier_configs SET max_copies = 3 WHERE tier IN ('STANDARD', 'ENTERPRISE');
