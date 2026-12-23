-- These features are always on. Remove stale per-org overrides.
DELETE FROM private.org_feature_flags
WHERE name IN (
    'experimental.event_routing',
    'experimental.agent_async_ssh',
    'experimental.hoop_tunnel'
);
