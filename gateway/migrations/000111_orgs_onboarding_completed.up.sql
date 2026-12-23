BEGIN;
SET search_path TO private;

-- Keep setup milestones once reached. A live check can regress when an agent goes offline.

-- {"<step_key>": "<RFC3339 first completion>"} — presence is what counts.
ALTER TABLE orgs ADD COLUMN IF NOT EXISTS onboarding_steps JSONB NOT NULL DEFAULT '{}';

-- NULL means the org is still onboarding.
ALTER TABLE orgs ADD COLUMN IF NOT EXISTS onboarding_completed_at TIMESTAMP NULL;

COMMIT;
