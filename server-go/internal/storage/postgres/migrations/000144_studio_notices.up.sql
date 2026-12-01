-- The Studio notice banner (EXC-950): one short message an admin posts for every
-- signed-in developer, such as a known issue or maintenance. Rows are kept after
-- they end, as a history. A new table nothing else reads, so a release that
-- predates it runs unchanged.
CREATE TABLE IF NOT EXISTS studio_notices (
    id         TEXT PRIMARY KEY,
    text       TEXT NOT NULL CHECK (char_length(text) BETWEEN 1 AND 280),
    level      TEXT NOT NULL CHECK (level IN ('info', 'warning', 'incident')),
    link       TEXT CHECK (link IS NULL OR (link LIKE 'https://%' AND char_length(link) <= 500)),
    starts_at  TIMESTAMPTZ NOT NULL,
    ends_at    TIMESTAMPTZ NOT NULL,
    created_by TEXT NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    CHECK (ends_at >= starts_at)
);
CREATE INDEX IF NOT EXISTS idx_studio_notices_window ON studio_notices (ends_at DESC, starts_at DESC);
