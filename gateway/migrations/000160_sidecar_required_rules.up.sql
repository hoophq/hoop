BEGIN;

SET search_path TO private;

-- The rules each listener must have bound before the plane serves it
-- (ENG-1249): [{"kind", "rule_name", "listener_name"}]. A listener with an
-- entry that no binding matches is left out of the served document.
ALTER TABLE sidecars
    ADD COLUMN IF NOT EXISTS required_rules JSONB NOT NULL DEFAULT '[]'::jsonb;

COMMIT;
