BEGIN;

SET search_path TO private;

-- A request to run the sidecar mirror reconcile once. At startup the gateway
-- reads only this table. When it has a row, the gateway runs the reconcile in
-- the background and deletes the rows it ran for
-- (services.ReconcileRequestedSidecarListenerConnections). Between runs, the
-- sidecar write path keeps the mirrors in step.
--
-- A migration that changes what services.ProjectListeners renders for a stored
-- listener inserts a row whose reason ends with "projection <digest>"
-- (TestAProjectionChangeShipsWithAReconcileMigration).
-- To run it by hand, as after a rollback to a gateway that does not write
-- mirrors or after a bulk SQL load, insert a row and restart the gateway:
--   INSERT INTO private.sidecar_mirror_reconcile_requests (reason) VALUES ('manual');
CREATE TABLE IF NOT EXISTS sidecar_mirror_reconcile_requests (
    id           BIGSERIAL PRIMARY KEY,
    reason       TEXT NOT NULL,
    requested_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

-- Until this migration, the reconcile ran at every startup. This run covers
-- what it left to that run: the listeners 000129 left out (a protocol it does
-- not map, a name in use, too long or of an agent's resource, and every org
-- without beta.sidecar_listeners), and any mirror that fell behind since the
-- last startup.
INSERT INTO sidecar_mirror_reconcile_requests (reason)
VALUES ('000162: the listeners 000129 left out, and drift before the startup reconcile was removed; projection 1179b7fba1c5e77169b6eacf41d416a07231c98007015e1b378f4bdbc6ee073f');

COMMIT;
