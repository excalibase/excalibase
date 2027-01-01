-- When the click, or the job itself, last wrote the state of its project. A state that is newer (state_since, 000209) was
-- written by somebody else, also by an older server that knows no job: the customer has taken the work back.
-- old-binary-safe: the previous release never names this column; a row it leaves alone keeps its value
ALTER TABLE due_work ADD COLUMN IF NOT EXISTS said_at TIMESTAMPTZ NOT NULL DEFAULT now();
