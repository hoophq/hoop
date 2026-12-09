BEGIN;

SET search_path TO private;

ALTER TABLE reviews
    DROP COLUMN IF EXISTS distinct_approvers;

COMMIT;
