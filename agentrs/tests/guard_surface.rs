//! The written contract for the guard boundary.
//!
//! `agentrs` reaches the RDP PII guard only through `crate::guard`, a
//! re-export of the `hoop-rdp-guard` crate. A default build links the
//! passthrough stub in `rdp-guard-stub/`; `agentrs/cargo-libhoop` links
//! `rdp-guard/` from `hoophq/libhoop`, pinned to a commit on libhoop main.
//! Both must expose the same surface, or swapping one for the other stops
//! being a build-time concern and becomes a compile error in whichever
//! repository the drift was not introduced in.
//!
//! This file is the contract both have to satisfy, and CI runs it under both
//! flavors (`Rust Unit Test (stub, no libhoop)` and `Rust Unit Test
//! (libhoop)`). Every item is named with its exact type, so argument types,
//! return types, receivers and generic instantiation are all part of the
//! assertion.
//!
//! The surface assertions call nothing. Behavior is tested where it lives:
//! the stub's refusal in `src/guard.rs`, the hold-and-release pipeline in
//! libhoop's `rdp-guard` suite. The two tests below cover only the delegation
//! semantics the transport relies on, identical in both crates.
//!
//! When adding to the boundary: add it here too, and to both crates.

use std::collections::HashMap;

use agentrs::guard;
use tokio::io::DuplexStream;

#[allow(unused)]
fn surface() {
    // Capability advertised to the gateway at connect time. The gateway
    // refuses a guarded session against an agent that reports false.
    let _: fn() -> bool = guard::supports_pii_guard;

    // Delegation check over SessionStarted metadata.
    let _: fn(&HashMap<String, String>) -> bool = guard::guard_requested;

    // Wire constant shared with gateway/broker/protocol_rdp.go.
    let _: &str = guard::PII_GUARD_METADATA_KEY;

    // Build-time marker: whether an enforcement engine was linked at all.
    // Distinct from supports_pii_guard(), which is a runtime question about
    // endpoints. The libhoop feature asserts it (src/guard.rs).
    let _: bool = guard::ENFORCEMENT_AVAILABLE;

    // Resolution: Ok(None) = unguarded, Err = fail closed. Never a silent
    // fallback to transparent forwarding.
    let _: fn(&HashMap<String, String>, &str) -> anyhow::Result<Option<guard::GuardConfig>> =
        guard::GuardConfig::resolve;

    // Guarded activation rewrites both halves of capability negotiation.
    let _: fn(&guard::GuardConfig, &[u8]) -> anyhow::Result<Option<Vec<u8>>> =
        guard::GuardConfig::pin_server_capability_frame;
    let _: fn(&guard::GuardConfig, &[u8]) -> anyhow::Result<Option<Vec<u8>>> =
        guard::GuardConfig::pin_client_capability_frame;

    // Valve construction, generic over the sink; instantiated at a concrete
    // AsyncWrite so the bound is asserted too.
    let _: fn(
        String,
        guard::GuardConfig,
        DuplexStream,
    ) -> anyhow::Result<(guard::Gate, guard::GateEvents)> = guard::Gate::spawn::<DuplexStream>;

    // Valve handle: shared-reference methods, so the ingest path and the event
    // loop can run concurrently under one select!.
    let _: fn(&guard::Gate, &[u8]) = guard::Gate::ingest;
    let _: fn(&guard::Gate) -> bool = guard::Gate::killed;

    // Events, already reduced to what the transport needs: neither the
    // detection model nor the policy enum crosses the boundary.
    let _: fn(&guard::GateEvent) -> bool = guard::GateEvent::is_terminal;
    let _: fn(&guard::GateEvent) -> Option<&[u8]> = guard::GateEvent::report_json;
    let _: fn(&guard::GateEvent) -> &str = guard::GateEvent::log_message;
}

/// Pins the async half. Awaiting inside a function that is never called still
/// type-checks the receivers and the future outputs exactly — an async fn
/// returns an anonymous `impl Future`, which cannot be named in a fn-pointer
/// type.
#[allow(unused)]
async fn async_surface(gate: &guard::Gate, events: &mut guard::GateEvents) {
    let _: () = guard::Gate::close(gate).await;
    let _: Option<guard::GateEvent> = guard::GateEvents::next(events).await;
}

/// The transport must never construct a guard the gateway did not ask for:
/// absent the `pii_guard` metadata key there is no delegation, so the session
/// is proxied transparently rather than refused.
#[test]
fn an_unrequested_guard_is_not_a_refusal() {
    let resolved = guard::GuardConfig::resolve(&HashMap::new(), "sid-surface")
        .expect("a session with no delegation must resolve cleanly, not error");
    assert!(
        resolved.is_none(),
        "no delegation means transparent forwarding"
    );
}

/// `guard_requested` and `GuardConfig::resolve` must agree about what counts
/// as delegation. If they disagree, a delegated session can be
/// forwarded unguarded — the exact bypass the capability handshake exists to
/// prevent.
#[test]
fn delegation_detection_agrees_with_resolution() {
    let metadata: HashMap<String, String> = [(
        guard::PII_GUARD_METADATA_KEY.to_string(),
        "enabled".to_string(),
    )]
    .into_iter()
    .collect();

    assert!(
        guard::guard_requested(&metadata),
        "the wire constant must be the key resolve() keys off"
    );

    // Delegated. Either the guard is built (libhoop, endpoints configured) or
    // the session is refused (stub always; libhoop without endpoints).
    // The one outcome that must never happen is Ok(None) — that would drop the
    // guard silently and proxy the session in the clear.
    match guard::GuardConfig::resolve(&metadata, "sid-surface") {
        Ok(Some(_)) => {}
        Err(_) => {}
        Ok(None) => panic!("a delegated guard resolved to None: the session would run unguarded"),
    }
}
