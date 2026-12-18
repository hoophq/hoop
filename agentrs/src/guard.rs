//! The boundary between the RDP transport and the PII guard.
//!
//! Everything in `agentrs` that is not the transport itself talks to the
//! guard only through this module: a re-export of the `hoop-rdp-guard` crate
//! (`rdp-guard/` in `hoophq/libhoop`), the hold-and-release enforcement
//! engine. `tests/guard_surface.rs` asserts the surface this crate uses.

pub use hoop_rdp_guard::*;
