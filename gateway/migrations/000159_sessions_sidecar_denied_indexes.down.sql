BEGIN;
SET search_path TO private;

DROP INDEX IF EXISTS index_sessions_denied;
DROP INDEX IF EXISTS index_sessions_sidecar;

COMMIT;
