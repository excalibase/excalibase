-- EXC-987: which host a Studio sign-in finishes on, fixed when it starts. Rows of the previous release default to Studio.
ALTER TABLE studio_oauth_states ADD COLUMN IF NOT EXISTS surface TEXT NOT NULL DEFAULT 'studio';
