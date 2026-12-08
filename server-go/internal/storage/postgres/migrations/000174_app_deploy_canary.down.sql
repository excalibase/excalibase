-- Abort (or promote) every running canary before rolling this back: the copies it runs and the share of traffic
-- they take live in the cluster, and the older server cannot see or end them. The rollback refuses until none runs.
DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM app_deploys WHERE status = 'canary') THEN
        RAISE EXCEPTION 'a canary deploy still runs: abort or promote every canary before rolling back migration 174';
    END IF;
END $$;
UPDATE app_deploys SET status = 'failed', finished_at = COALESCE(finished_at, now()) WHERE status = 'aborted';
ALTER TABLE app_deploys DROP CONSTRAINT IF EXISTS app_deploys_status_known;
ALTER TABLE app_deploys ADD CONSTRAINT app_deploys_status_known
    CHECK (status IN ('pending', 'rolling', 'succeeded', 'failed', 'superseded'));
