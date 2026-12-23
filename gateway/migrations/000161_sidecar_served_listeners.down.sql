BEGIN;

SET search_path TO private;

ALTER TABLE sidecars DROP COLUMN IF EXISTS served_listeners;

COMMIT;
