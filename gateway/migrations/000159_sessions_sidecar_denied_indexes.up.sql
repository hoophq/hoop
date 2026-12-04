-- A plain, blocking CREATE INDEX, as in 000141, which gives the reason.
BEGIN;
SET search_path TO private;

CREATE INDEX IF NOT EXISTS index_sessions_sidecar
    ON sessions (org_id, (metadata->'sidecar'->>'id'), created_at DESC, id DESC)
    WHERE origin = 'sidecar';

CREATE INDEX IF NOT EXISTS index_sessions_denied
    ON sessions (org_id, created_at DESC, id DESC)
    WHERE guardrails_info @> '[{}]'::jsonb;

COMMIT;
