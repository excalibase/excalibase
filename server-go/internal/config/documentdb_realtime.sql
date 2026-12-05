-- Realtime on a DocumentDB project (EXC-929): what the platform sets up, as the
-- superuser, in the database DocumentDB lives in. One file with two callers,
-- Kubernetes (the cluster's initdb, then the provisioning step) and a single
-- host (the container's bootstrap, then the same step). Every statement is
-- idempotent, so the step converges a project made before this existed.
-- Dollar quotes are tagged: CNPG's initdb job receives $$ as $.

-- Every table DocumentDB creates for a collection logs whole old rows, from the
-- moment it exists: a delete, and the old side of an update, are judged by the
-- subscriber's permission from that image alone. Any table in documentdb_data,
-- not only documents_<id>: a reshard builds a copy with CREATE TABLE ... LIKE,
-- which does not copy the replica identity, and renames it over the original.
CREATE SCHEMA IF NOT EXISTS excalibase_documentdb;
REVOKE ALL ON SCHEMA excalibase_documentdb FROM PUBLIC;

CREATE OR REPLACE FUNCTION excalibase_documentdb.replica_identity_full()
RETURNS event_trigger
LANGUAGE plpgsql
SECURITY DEFINER
SET search_path = pg_catalog, pg_temp
AS $fn$
DECLARE
  created record;
BEGIN
  FOR created IN
    SELECT n.nspname, c.relname
    FROM pg_event_trigger_ddl_commands() d
    JOIN pg_class c ON c.oid = d.objid
    JOIN pg_namespace n ON n.oid = c.relnamespace
    WHERE d.classid = 'pg_class'::regclass AND n.nspname = 'documentdb_data'
      AND c.relkind IN ('r', 'p') AND c.relreplident <> 'f'
  LOOP
    EXECUTE format('ALTER TABLE %I.%I REPLICA IDENTITY FULL', created.nspname, created.relname);
  END LOOP;
END
$fn$;
REVOKE ALL ON FUNCTION excalibase_documentdb.replica_identity_full() FROM PUBLIC;

-- Only CREATE tags, so the trigger's own ALTER TABLE does not fire it again.
-- ENABLE ALWAYS: it fires under session_replication_role = replica as well.
DO $trigger$
BEGIN
  IF NOT EXISTS (SELECT 1 FROM pg_event_trigger WHERE evtname = 'excalibase_documentdb_replica_identity_full') THEN
    CREATE EVENT TRIGGER excalibase_documentdb_replica_identity_full ON ddl_command_end
      WHEN TAG IN ('CREATE TABLE', 'CREATE TABLE AS', 'SELECT INTO')
      EXECUTE FUNCTION excalibase_documentdb.replica_identity_full();
  END IF;
END
$trigger$;
ALTER EVENT TRIGGER excalibase_documentdb_replica_identity_full ENABLE ALWAYS;

-- Tables created before the trigger, once.
DO $backfill$
DECLARE
  existing record;
BEGIN
  FOR existing IN
    SELECT n.nspname, c.relname
    FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
    WHERE n.nspname = 'documentdb_data' AND c.relkind IN ('r', 'p') AND c.relreplident <> 'f'
  LOOP
    EXECUTE format('ALTER TABLE %I.%I REPLICA IDENTITY FULL', existing.nspname, existing.relname);
  END LOOP;
END
$backfill$;

-- What the watcher reads: every collection table, and the catalog, so a rename
-- or a drop reaches it in stream order. Owned by the superuser; the watcher
-- neither creates nor changes it.
DO $publication$
BEGIN
  IF NOT EXISTS (SELECT 1 FROM pg_publication WHERE pubname = 'documentdb_watcher_pub') THEN
    CREATE PUBLICATION documentdb_watcher_pub
      FOR TABLES IN SCHEMA documentdb_data, TABLE documentdb_api_catalog.collections;
  END IF;
END
$publication$;

-- The watcher's slot owner registry, schema-qualified. The watcher role gets
-- this table and the catalog of collection names, nothing in documentdb_data:
-- it reads documents from the replication stream, never from the tables.
CREATE SCHEMA IF NOT EXISTS excalibase_cdc;
REVOKE ALL ON SCHEMA excalibase_cdc FROM PUBLIC;
CREATE TABLE IF NOT EXISTS excalibase_cdc.excalibase_cdc_slot_owners (
  slot_name    text PRIMARY KEY,
  owner_id     text NOT NULL,
  heartbeat_at timestamptz NOT NULL DEFAULT now(),
  released_at  timestamptz
);
REVOKE ALL ON excalibase_cdc.excalibase_cdc_slot_owners FROM PUBLIC;

-- The role is the project's cdc_watcher, made later by the project's role SQL;
-- the provisioning step runs this file again once it exists.
DO $grants$
BEGIN
  IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'cdc_watcher') THEN
    GRANT USAGE ON SCHEMA excalibase_cdc TO cdc_watcher;
    GRANT SELECT, INSERT, UPDATE ON excalibase_cdc.excalibase_cdc_slot_owners TO cdc_watcher;
    GRANT USAGE ON SCHEMA documentdb_api_catalog TO cdc_watcher;
    GRANT SELECT ON documentdb_api_catalog.collections TO cdc_watcher;
    -- DocumentDB's planner hook needs these on any function call. They also let
    -- the role call C functions that can crash the backend (command_node_worker)
    -- and check SCRAM passwords of any role. Accepted: the role already has
    -- REPLICATION, which decodes every document, and is platform-held, never a tenant's.
    GRANT USAGE ON SCHEMA documentdb_core, documentdb_api_internal TO cdc_watcher;
  END IF;
END
$grants$;
