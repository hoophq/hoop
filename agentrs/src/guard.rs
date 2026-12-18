//! The boundary between the RDP transport and the PII guard.
//!
//! Everything in `agentrs` that is not the transport itself talks to the
//! guard only through this module, a re-export of the `hoop-rdp-guard` crate.
//! Which crate that is, is chosen at build time:
//!
//! - Default (`rdp-guard-stub/`): a passthrough stub that builds with no
//!   access to `hoophq/libhoop`. RDP is proxied normally with no detection and
//!   no redaction, `supports_pii_guard()` is a compile-time `false`, and
//!   `GuardConfig` is an uninhabited type so the guarded branch cannot be
//!   reached. A session the gateway tried to delegate is refused by
//!   `GuardConfig::resolve` rather than forwarded unguarded.
//! - `agentrs/cargo-libhoop`: `rdp-guard/` from `hoophq/libhoop`, the real
//!   hold-and-release guard, with the `libhoop` feature on.
//!
//! Both crates expose an identical surface; `tests/guard_surface.rs` asserts
//! that and runs under both flavors in CI.

pub use hoop_rdp_guard::*;

/// Refuses to build a `libhoop` agent that cannot enforce.
///
/// The failure this prevents is silent: if the libhoop patch does not apply
/// (a moved stub path, a dropped `--config`), cargo only warns, links the
/// stub, every test passes, and the published `hoop_rs` never enforces.
/// Nothing downstream notices, because an agent that reports
/// `supports_pii_guard=false` is a legitimate state the gateway handles by
/// refusing guarded sessions. A runtime probe cannot catch it either:
/// `supports_pii_guard()` is false without the OCR and Presidio endpoints,
/// and cross-compiled release artifacts do not run on the build host.
#[cfg(feature = "libhoop")]
const _: () = assert!(
    hoop_rdp_guard::ENFORCEMENT_AVAILABLE,
    "the libhoop feature is on but the RDP guard linked is the passthrough \
     stub; build with agentrs/cargo-libhoop"
);

/// The stub's runtime contract: a delegated session fails closed.
#[cfg(all(test, not(feature = "libhoop")))]
mod stub_tests {
    use std::collections::HashMap;

    fn metadata(pairs: &[(&str, &str)]) -> HashMap<String, String> {
        pairs
            .iter()
            .map(|(k, v)| ((*k).to_string(), (*v).to_string()))
            .collect()
    }

    #[test]
    fn links_no_enforcement_engine() {
        assert!(!super::ENFORCEMENT_AVAILABLE);
        assert!(!super::supports_pii_guard());
    }

    #[test]
    fn unguarded_session_resolves_to_no_guard() {
        let m = metadata(&[("pii_guard", "disabled")]);
        assert!(super::GuardConfig::resolve(&m, "sid-1").unwrap().is_none());
        assert!(
            super::GuardConfig::resolve(&metadata(&[]), "sid-2")
                .unwrap()
                .is_none()
        );
    }

    /// The SessionStarted metadata a gateway sends when RDP masking is on.
    /// `handle_session_started` resolves the guard first and returns this
    /// error, so the session is never stored and no RDP proxy starts.
    #[test]
    fn masking_required_session_fails_closed() {
        let m = metadata(&[
            ("pii_guard", "enabled"),
            ("target_address", "10.0.0.5:3389"),
            ("username", "alice"),
            ("password", "secret"),
            ("proxy_user", "proxy-secret"),
            ("client_address", "127.0.0.1:50000"),
        ]);
        let err = super::GuardConfig::resolve(&m, "sid-3")
            .expect_err("a delegated guard this build cannot enforce must refuse the session");
        let msg = format!("{err:#}");
        assert!(msg.contains("sid-3"), "error must name the session: {msg}");
        assert!(
            msg.contains("RDP masking needs an agent built with libhoop"),
            "error must explain the missing library: {msg}"
        );
    }
}
