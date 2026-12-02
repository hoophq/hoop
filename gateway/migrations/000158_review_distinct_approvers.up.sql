BEGIN;

SET search_path TO private;

-- When true, each approval group on a multi-group review must be approved by a
-- different user (CODEOWNERS / second-pair-of-eyes semantics).
ALTER TABLE reviews
    ADD COLUMN IF NOT EXISTS distinct_approvers BOOLEAN NOT NULL DEFAULT FALSE;

COMMIT;
