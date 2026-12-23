BEGIN;

SET search_path TO private;

-- AI routing stores groups, notified users, channels, reason and fallback.
-- Static routing leaves this null.
ALTER TABLE reviews ADD COLUMN IF NOT EXISTS routing JSONB;

COMMIT;
