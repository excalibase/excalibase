DO $$
BEGIN
  IF EXISTS (SELECT 1 FROM database_instances WHERE kind = 'READ_REPLICA') THEN
    RAISE EXCEPTION 'read replicas exist: promote or delete them before rolling back';
  END IF;
END $$;
ALTER TABLE tier_configs DROP COLUMN max_replicas;
DROP INDEX database_instances_source_project_idx;
ALTER TABLE database_instances DROP COLUMN source_project_id;
ALTER TABLE database_instances DROP COLUMN kind;
