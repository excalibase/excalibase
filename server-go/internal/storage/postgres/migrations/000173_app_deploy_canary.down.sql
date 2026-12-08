UPDATE app_deploys SET status = 'failed', finished_at = COALESCE(finished_at, now()) WHERE status IN ('canary', 'aborted');
ALTER TABLE app_deploys DROP CONSTRAINT IF EXISTS app_deploys_status_known;
ALTER TABLE app_deploys ADD CONSTRAINT app_deploys_status_known
    CHECK (status IN ('pending', 'rolling', 'succeeded', 'failed', 'superseded'));
