-- The platform database's own role (EXC-910): it owns the database and everything in it and is no
-- superuser, as the Kubernetes chart's platform role is. Run by platform-db-role.sh as the bootstrap
-- superuser, on every start of the stack, so a new install and an upgrade take the same path.
-- Variables: role (the name) on the psql command line; the password in the environment as
-- PLATFORM_ROLE_PASSWORD, so it is in no process listing.
--
-- Left to the superuser: default privileges, large objects, publications, event triggers, text search
-- configurations, collations, statistics objects and extensions are not handed over. A change that needs
-- one of them is made as the bootstrap superuser (docker exec excalibase-postgres psql -U excalibase).
\getenv pw PLATFORM_ROLE_PASSWORD

-- One run at a time: two sessions altering the same role fail with "tuple concurrently updated" (or
-- "role already exists"), and two pods can start this at once. The lock lasts for this psql session.
SELECT pg_advisory_lock(hashtextextended('platform-db-role', 0));

SELECT format('CREATE ROLE %I', :'role')
WHERE NOT EXISTS (SELECT FROM pg_roles WHERE rolname = :'role') \gexec

SELECT format('ALTER ROLE %I WITH LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS PASSWORD %L', :'role', :'pw') \gexec

-- What the bootstrap superuser built before the role existed passes to it. REASSIGN OWNED cannot be used:
-- it refuses the bootstrap superuser, whose system objects the database needs.
SELECT format('ALTER DATABASE %I OWNER TO %I', current_database(), :'role')
FROM pg_database WHERE datname = current_database() AND datdba = current_user::regrole \gexec

SELECT format('ALTER SCHEMA %I OWNER TO %I', nspname, :'role')
FROM pg_namespace
WHERE nspowner = current_user::regrole AND nspname NOT LIKE 'pg\_%' AND nspname <> 'information_schema' \gexec

-- A sequence a column owns follows its table, and what an extension made stays the extension's.
SELECT format(CASE c.relkind
                WHEN 'v' THEN 'ALTER VIEW %s OWNER TO %I'
                WHEN 'm' THEN 'ALTER MATERIALIZED VIEW %s OWNER TO %I'
                WHEN 'S' THEN 'ALTER SEQUENCE %s OWNER TO %I'
                WHEN 'c' THEN 'ALTER TYPE %s OWNER TO %I'
                WHEN 'f' THEN 'ALTER FOREIGN TABLE %s OWNER TO %I'
                ELSE 'ALTER TABLE %s OWNER TO %I' END,
              c.oid::regclass, :'role')
FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
WHERE c.relowner = current_user::regrole
  AND n.nspname NOT LIKE 'pg\_%' AND n.nspname <> 'information_schema'
  AND c.relkind IN ('r', 'p', 'v', 'm', 'S', 'c', 'f')
  AND NOT EXISTS (SELECT 1 FROM pg_depend d WHERE d.classid = 'pg_class'::regclass AND d.objid = c.oid
                  AND (d.deptype = 'e' OR (c.relkind = 'S' AND d.deptype IN ('a', 'i'))))
 \gexec

SELECT format('ALTER %s %s OWNER TO %I', CASE p.prokind WHEN 'p' THEN 'PROCEDURE' WHEN 'a' THEN 'AGGREGATE' ELSE 'FUNCTION' END,
              p.oid::regprocedure, :'role')
FROM pg_proc p JOIN pg_namespace n ON n.oid = p.pronamespace
WHERE p.proowner = current_user::regrole
  AND n.nspname NOT LIKE 'pg\_%' AND n.nspname <> 'information_schema'
  AND NOT EXISTS (SELECT 1 FROM pg_depend d WHERE d.classid = 'pg_proc'::regclass AND d.objid = p.oid AND d.deptype = 'e') \gexec

SELECT format('ALTER TYPE %s OWNER TO %I', t.oid::regtype, :'role')
FROM pg_type t JOIN pg_namespace n ON n.oid = t.typnamespace
WHERE t.typowner = current_user::regrole AND t.typtype IN ('e', 'd', 'r', 'm')
  AND n.nspname NOT LIKE 'pg\_%' AND n.nspname <> 'information_schema'
  AND NOT EXISTS (SELECT 1 FROM pg_depend d WHERE d.classid = 'pg_type'::regclass AND d.objid = t.oid AND d.deptype IN ('e', 'i')) \gexec
