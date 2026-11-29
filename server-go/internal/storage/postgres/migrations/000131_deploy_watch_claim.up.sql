-- Which replica is watching an unfinished deploy (or running its pre-deploy command), until when by
-- the database's clock. A replica renews it while it works; another takes the deploy over once it lapses.
ALTER TABLE app_deploys ADD COLUMN IF NOT EXISTS watch_owner TEXT;
ALTER TABLE app_deploys ADD COLUMN IF NOT EXISTS watch_until TIMESTAMPTZ;
