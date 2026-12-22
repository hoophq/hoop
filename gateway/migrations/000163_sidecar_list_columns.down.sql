BEGIN;

SET search_path TO private;

DROP TRIGGER IF EXISTS sidecars_set_list_columns ON sidecars;
DROP FUNCTION IF EXISTS private.sidecars_set_list_columns();

ALTER TABLE sidecars
    DROP COLUMN IF EXISTS configuration_hash,
    DROP COLUMN IF EXISTS configuration_summary,
    DROP COLUMN IF EXISTS reported_configuration_summary;

DROP FUNCTION IF EXISTS private.sidecar_configuration_summary(jsonb);
DROP FUNCTION IF EXISTS private.sidecar_summary_listener(jsonb);
DROP FUNCTION IF EXISTS private.sidecar_summary_mask(jsonb);
DROP FUNCTION IF EXISTS private.sidecar_summary_guardrails(jsonb);
DROP FUNCTION IF EXISTS private.sidecar_summary_rules(jsonb, boolean);
DROP FUNCTION IF EXISTS private.sidecar_summary_bool(jsonb);
DROP FUNCTION IF EXISTS private.sidecar_summary_text(jsonb);
DROP FUNCTION IF EXISTS private.sidecar_summary_pair(text, jsonb);

COMMIT;
