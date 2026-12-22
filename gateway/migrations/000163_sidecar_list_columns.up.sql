BEGIN;

SET search_path TO private;

-- ENG-1154. The sidecar list read each configuration whole and computed its
-- md5 on every call. The database now keeps the hash and a summary of each
-- document in columns, written with the document by a trigger.
--
-- The summary keeps the keys the fleet pages read from the list (GET
-- /sidecars?view=summary), with the meaning they have in the document:
--   load_from_disk
--   listeners[]: name, protocol, analyzer {high, medium, low},
--                guardrails {rules[] {name, type}}, mask {rules, enabled}
--   guardrails {rules[] {name, type}}, mask {rules, enabled}
--   analyzer {provider, use_hoop_llm_provider, model, prompt}
--   rule_library {guardrails[] {name, type}, mask[] {name}}
-- A mask rule keeps only {name}. Absent, null and [] stay apart where the
-- sidecar reads them apart: guardrails rules [] turns the inherited rules
-- off, mask rules null replaces them with none. To change the summary,
-- replace these functions and rewrite the column in a new migration.
--
-- The functions are IMMUTABLE: the result depends on the document only.
-- jsonb_build_object and jsonb_agg are only STABLE because of the types
-- whose text depends on settings, such as timestamptz; they receive only
-- jsonb and text here.

-- One key of an object. No key when value is SQL NULL, so an absent key
-- stays absent; a JSON null is kept.
CREATE OR REPLACE FUNCTION private.sidecar_summary_pair(key text, value jsonb) RETURNS jsonb
LANGUAGE sql IMMUTABLE AS $$
    SELECT CASE WHEN value IS NULL THEN '{}'::jsonb ELSE jsonb_build_object(key, value) END
$$;

-- A non-empty JSON string, else SQL NULL.
CREATE OR REPLACE FUNCTION private.sidecar_summary_text(value jsonb) RETURNS jsonb
LANGUAGE sql IMMUTABLE AS $$
    SELECT CASE WHEN jsonb_typeof(value) = 'string' AND value <> '""'::jsonb THEN value END
$$;

-- A JSON boolean, else SQL NULL.
CREATE OR REPLACE FUNCTION private.sidecar_summary_bool(value jsonb) RETURNS jsonb
LANGUAGE sql IMMUTABLE AS $$
    SELECT CASE WHEN jsonb_typeof(value) = 'boolean' THEN value END
$$;

-- Each rule of a list as {name, type}, or {name} without with_type, in
-- order. SQL NULL when rules is not a list.
CREATE OR REPLACE FUNCTION private.sidecar_summary_rules(rules jsonb, with_type boolean) RETURNS jsonb
LANGUAGE sql IMMUTABLE AS $$
    SELECT CASE WHEN jsonb_typeof(rules) = 'array' THEN COALESCE((
        SELECT jsonb_agg(
            private.sidecar_summary_pair('name', private.sidecar_summary_text(r->'name'))
            || CASE WHEN with_type THEN private.sidecar_summary_pair('type', private.sidecar_summary_text(r->'type')) ELSE '{}'::jsonb END
            ORDER BY n)
        FROM jsonb_array_elements(rules) WITH ORDINALITY AS t(r, n)), '[]'::jsonb) END
$$;

CREATE OR REPLACE FUNCTION private.sidecar_summary_guardrails(g jsonb) RETURNS jsonb
LANGUAGE sql IMMUTABLE AS $$
    SELECT CASE WHEN jsonb_typeof(g) = 'object' THEN
        private.sidecar_summary_pair('rules', private.sidecar_summary_rules(g->'rules', true)) END
$$;

-- rules that is not a list keeps its value: the sidecar reads its bytes.
CREATE OR REPLACE FUNCTION private.sidecar_summary_mask(m jsonb) RETURNS jsonb
LANGUAGE sql IMMUTABLE AS $$
    SELECT CASE WHEN jsonb_typeof(m) = 'object' THEN
        private.sidecar_summary_pair('rules', CASE WHEN m ? 'rules'
            THEN COALESCE(private.sidecar_summary_rules(m->'rules', false), m->'rules') END)
        || private.sidecar_summary_pair('enabled', private.sidecar_summary_bool(m->'enabled')) END
$$;

CREATE OR REPLACE FUNCTION private.sidecar_summary_listener(l jsonb) RETURNS jsonb
LANGUAGE sql IMMUTABLE AS $$
    SELECT private.sidecar_summary_pair('name', private.sidecar_summary_text(l->'name'))
        || private.sidecar_summary_pair('protocol', private.sidecar_summary_text(l->'protocol'))
        || private.sidecar_summary_pair('analyzer', CASE WHEN jsonb_typeof(l->'analyzer') = 'object' THEN
               private.sidecar_summary_pair('high', private.sidecar_summary_text(l->'analyzer'->'high'))
            || private.sidecar_summary_pair('medium', private.sidecar_summary_text(l->'analyzer'->'medium'))
            || private.sidecar_summary_pair('low', private.sidecar_summary_text(l->'analyzer'->'low')) END)
        || private.sidecar_summary_pair('guardrails', private.sidecar_summary_guardrails(l->'guardrails'))
        || private.sidecar_summary_pair('mask', private.sidecar_summary_mask(l->'mask'))
$$;

-- SQL NULL when doc is not an object, such as a NULL reported_configuration.
CREATE OR REPLACE FUNCTION private.sidecar_configuration_summary(doc jsonb) RETURNS jsonb
LANGUAGE sql IMMUTABLE AS $$
    SELECT CASE WHEN jsonb_typeof(doc) = 'object' THEN
        private.sidecar_summary_pair('load_from_disk', private.sidecar_summary_bool(doc->'load_from_disk'))
        || private.sidecar_summary_pair('listeners', CASE WHEN jsonb_typeof(doc->'listeners') = 'array' THEN (
            SELECT jsonb_agg(private.sidecar_summary_listener(l) ORDER BY n)
            FROM jsonb_array_elements(doc->'listeners') WITH ORDINALITY AS t(l, n)) END)
        || private.sidecar_summary_pair('guardrails', private.sidecar_summary_guardrails(doc->'guardrails'))
        || private.sidecar_summary_pair('mask', private.sidecar_summary_mask(doc->'mask'))
        || private.sidecar_summary_pair('analyzer', CASE WHEN jsonb_typeof(doc->'analyzer') = 'object' THEN
               private.sidecar_summary_pair('provider', private.sidecar_summary_text(doc->'analyzer'->'provider'))
            || private.sidecar_summary_pair('use_hoop_llm_provider', private.sidecar_summary_bool(doc->'analyzer'->'use_hoop_llm_provider'))
            || private.sidecar_summary_pair('model', private.sidecar_summary_text(doc->'analyzer'->'model'))
            || private.sidecar_summary_pair('prompt', private.sidecar_summary_text(doc->'analyzer'->'prompt')) END)
        || private.sidecar_summary_pair('rule_library', CASE WHEN jsonb_typeof(doc->'rule_library') = 'object' THEN
               private.sidecar_summary_pair('guardrails', NULLIF(private.sidecar_summary_rules(doc->'rule_library'->'guardrails', true), '[]'::jsonb))
            || private.sidecar_summary_pair('mask', NULLIF(private.sidecar_summary_rules(doc->'rule_library'->'mask', false), '[]'::jsonb)) END)
    END
$$;

-- Plain nullable columns, not generated ones: ADD COLUMN without a default
-- changes only the catalog, and a generated column rewrites the table under
-- an ACCESS EXCLUSIVE lock that stops sidecar login and token auth.
-- Rows written before this migration keep NULL until the gateway fills them
-- in small batches after boot (models.BackfillSidecarListColumns); until
-- then the reads compute the values. configuration_hash IS NULL marks such
-- a row.
ALTER TABLE sidecars
    ADD COLUMN IF NOT EXISTS configuration_hash TEXT NULL,
    ADD COLUMN IF NOT EXISTS configuration_summary JSONB NULL,
    ADD COLUMN IF NOT EXISTS reported_configuration_summary JSONB NULL;

-- Same hash expression the reads computed, so a hash read before this
-- migration stays equal. A row not yet filled gets all three columns; else
-- only a changed document is computed again.
CREATE OR REPLACE FUNCTION private.sidecars_set_list_columns() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    IF TG_OP = 'INSERT' OR OLD.configuration_hash IS NULL
        OR NEW.configuration IS DISTINCT FROM OLD.configuration THEN
        NEW.configuration_hash := md5(NEW.configuration::text);
        NEW.configuration_summary := private.sidecar_configuration_summary(NEW.configuration);
    END IF;
    IF TG_OP = 'INSERT' OR OLD.configuration_hash IS NULL
        OR NEW.reported_configuration IS DISTINCT FROM OLD.reported_configuration THEN
        NEW.reported_configuration_summary := private.sidecar_configuration_summary(NEW.reported_configuration);
    END IF;
    RETURN NEW;
END
$$;

DROP TRIGGER IF EXISTS sidecars_set_list_columns ON sidecars;
CREATE TRIGGER sidecars_set_list_columns
    BEFORE INSERT OR UPDATE OF configuration, reported_configuration ON sidecars
    FOR EACH ROW EXECUTE FUNCTION private.sidecars_set_list_columns();

COMMIT;
