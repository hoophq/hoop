BEGIN;

SET search_path TO private;

-- The listener names of the last document the handshake served each sidecar
-- (ENG-1249). A listener named here stays served when a required rule is
-- unbound from it; required_rules holds only a listener not served yet.
ALTER TABLE sidecars
    ADD COLUMN IF NOT EXISTS served_listeners TEXT[] NOT NULL DEFAULT '{}';

-- A sidecar the plane served before this column runs its stored listeners,
-- less those a required rule could hold.
UPDATE sidecars s SET served_listeners = ARRAY(
    SELECT l->>'name' FROM jsonb_array_elements(s.configuration->'listeners') AS l
    WHERE l->>'name' IS NOT NULL AND NOT EXISTS (
        SELECT 1 FROM jsonb_array_elements(s.required_rules) AS r
        WHERE r->>'listener_name' = l->>'name'))
WHERE s.served_revision IS NOT NULL
    AND jsonb_typeof(s.configuration->'listeners') = 'array';

COMMIT;
