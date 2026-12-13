DROP TRIGGER IF EXISTS serverless_state_log_trigger ON serverless_waker_routes;
DROP FUNCTION IF EXISTS serverless_state_log_append();
DROP TABLE IF EXISTS serverless_state_log;
