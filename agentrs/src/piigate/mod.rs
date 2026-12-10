//! Realtime hold-and-release PII guard on the RDP server->client stream.
//!
//! Port of `gateway/rdp/piigate.go` to the agent: the gate runs where the
//! plaintext already flows (between the proxy's two TLS legs), so the
//! gateway only ever receives frames the analyzer cleared.
//!
//! Bytes ingested from the server are framed into PDUs; bitmap payloads are
//! extracted and queued alongside the wire bytes. The analysis task
//! composites queued PDUs into a shadow framebuffer and releases them in
//! batches, where a batch never repaints rows it has already dirtied: a PDU
//! that would overwrite (or touch the padded text lines of) rows dirtied by
//! the current batch seals the batch, forcing the intermediate screen state
//! to be analyzed BEFORE the overwrite is released. On detection the held
//! bytes are dropped and a [`GateEvent::Detection`] is emitted.
//!
//! Enforcement semantics — the precise guarantee is:
//!
//! > Every forwarded pixel was analyzed in its final on-screen position for
//! > the batch that delivered it, and content that is painted and then
//! > overwritten is analyzed in its intermediate state before the overwrite
//! > is forwarded — regardless of how briefly it would have been visible.
//!
//! The remaining, deliberate exceptions:
//! - PDU atomicity floor: a PDU is the smallest forwardable unit. Patches
//!   that overwrite each other WITHIN one PDU are analyzed at the PDU-final
//!   state only.
//! - Progressive rendering: the client renders a batch PDU by PDU. Within a
//!   batch, partially-applied states mix already-analyzed old content with
//!   new content — but only across non-intersecting padded bands (same-band
//!   mixing seals the batch), so no unanalyzed text line is ever composed.
//! - Analysis errors (OCR/Presidio failure or timeout) fail CLOSED: the held
//!   batch is dropped and the session terminated, since an unverified frame
//!   must never be delivered and there is nothing to redact without an OCR
//!   result. Unframeable data (which carries no decodable pixels) fails OPEN.
//!   Backlog overflow (analyzer slower than the stream) also fails CLOSED
//!   (see [`MAX_HELD_BYTES`]).
//! - Detection accuracy is bounded by OCR + Presidio: the pipeline
//!   guarantees every state is INSPECTED, not that the detector is
//!   infallible.

pub mod analyze;
pub mod bands;
pub mod capabilities;
pub mod canvas;
pub mod config;
pub mod framing;
pub mod metrics;
pub mod ocr;
pub mod presidio;
pub mod report;
pub mod rewrite;
#[cfg(test)]
pub mod testpdu;

use std::sync::Arc;

use bytes::{Bytes, BytesMut};
use parking_lot::Mutex;
use tokio::io::{AsyncWrite, AsyncWriteExt as _};
use tokio::sync::{mpsc, Notify};
use tokio_util::sync::CancellationToken;
use tracing::{info, warn};

use analyze::Analyzer;
use bands::DirtyBands;
use canvas::{ShadowCanvas, MAX_CANVAS_DIM};
use framing::{pdu_size, BitmapPatch, FastPathParser};
use metrics::LatencyAggregator;
use presidio::SnapshotResult;

/// Caps the per-session backlog awaiting analysis (PDU bytes plus their
/// extracted bitmap payloads). If the analyzer cannot keep up (or is being
/// flooded to force it to lag), the gate fails CLOSED: letting the backlog
/// through unanalyzed would be the obvious bypass, and letting it grow is an
/// OOM vector.
pub const MAX_HELD_BYTES: usize = 32 << 20;

/// Caps how many PDU bytes are coalesced into one sink write: enough to
/// amortize per-write overhead, small enough that a MAX_HELD_BYTES-sized
/// batch never doubles peak memory with a giant copy.
const FORWARD_CHUNK_BYTES: usize = 256 << 10;

/// Unframeable-tail cap: if buffered bytes that frame to nothing grow past
/// any sane PDU size, the stream is not something we can frame — fail open
/// so the session keeps working (bitmaps always arrive as Fast-Path, which
/// we CAN frame; this path carries no decodable pixels).
const MAX_UNFRAMEABLE_TAIL: usize = 128 * 1024;

/// What the gate does when PII is detected in a cleared batch.
#[derive(Debug, Clone, Copy, PartialEq, Eq, Default)]
pub enum GatePolicy {
    /// Drop the held frames and terminate the session (the original PoC
    /// behavior). A Detection event is emitted and forwarding stops.
    #[default]
    Kill,
    /// Blank the detected regions in the batch's pixels and forward the
    /// rewritten frames; the session continues. A Detection event is still
    /// emitted (for audit), but the gate keeps running.
    Redact,
    /// Blank the detected regions AND terminate after forwarding the
    /// redacted batch — strictest: the client never sees the PII and the
    /// session is killed, leaving a clean recording as evidence.
    RedactAndKill,
}

impl GatePolicy {
    fn redacts(self) -> bool {
        matches!(self, GatePolicy::Redact | GatePolicy::RedactAndKill)
    }
    /// Whether a PII detection terminates the session under this policy.
    ///
    /// Kill and RedactAndKill stop the session on detection; plain Redact
    /// keeps it running (the detection is forwarded blanked, and the
    /// `Detection` event is informational/audit only — the session owner must
    /// NOT tear down on it).
    pub fn kills_after_detection(self) -> bool {
        matches!(self, GatePolicy::Kill | GatePolicy::RedactAndKill)
    }
}

/// Terminal gate events. For Kill/RedactAndKill the session owner must
/// terminate on a Detection; for Redact the Detection is informational and
/// the gate keeps running. Overload always terminates.
#[derive(Debug)]
pub enum GateEvent {
    /// PII was detected. Under Kill/RedactAndKill the held frames were
    /// dropped (Kill) or the redacted batch was forwarded then forwarding
    /// stops (RedactAndKill); under Redact the batch was forwarded with the
    /// PII blanked and the gate continues.
    Detection(SnapshotResult),
    /// The held backlog exceeded [`MAX_HELD_BYTES`]; the backlog was dropped
    /// (fail-closed).
    Overload { dropped_bytes: usize },
    /// Analysis (OCR/Presidio) failed, so the batch could not be verified
    /// clean. The held batch was dropped and the gate terminated (fail-closed)
    /// — always terminal regardless of policy, since there is no verified
    /// frame to deliver and nothing to redact.
    AnalysisError,
}

/// One framed PDU awaiting analysis clearance: the exact wire bytes to
/// forward plus the bitmap payloads it carried.
///
/// `data` is a zero-copy slice of the ingest tail (`BytesMut::split_to` +
/// `freeze`). Backlog accounting ([`GatePdu::size`], `queued_bytes`) counts
/// LOGICAL payload bytes, not allocator-retained memory: `Bytes` slices from
/// one ingest share their backing slab, which is freed only when every slice
/// into it is dropped. Queued PDUs are drained and dropped together per
/// batch, so the retained overshoot is bounded by the slab tails and stays
/// proportional to the accounted backlog — but [`MAX_HELD_BYTES`] is a cap
/// on the logical backlog, not an exact heap bound.
struct GatePdu {
    data: Bytes,
    patches: Vec<BitmapPatch>,
}

impl GatePdu {
    fn size(&self) -> usize {
        self.data.len() + self.patches.iter().map(|p| p.data.len()).sum::<usize>()
    }
}

struct GateState {
    queue: Vec<GatePdu>,
    queued_bytes: usize,
    tail: BytesMut,
    parser: FastPathParser,
    killed: bool,
    closed: bool,
}

/// The set of PII regions currently on the client's screen that must keep being
/// blanked on every forwarded frame. Detections persist here across batches
/// (OCR runs only on dirty bands, so a static secret is not re-detected every
/// frame) and are reconciled away only when a RE-OCR of their band confirms
/// they are gone. Owned by the single analysis task; not shared, so no lock.
#[derive(Default)]
struct ActivePii {
    rects: Vec<presidio::EntityDetection>,
}

impl ActivePii {
    /// Reconciles the active set after a batch whose CHANGED regions are
    /// `bands` (derived from patches that actually altered pixels) and whose
    /// fresh OCR of those regions produced `fresh`.
    ///
    /// The invariant: a redacted region must keep being blanked until its
    /// PIXELS change. The shadow canvas holds the true (unredacted) screen while
    /// the client holds the redacted version, so a byte-identical RDP repaint of
    /// a redacted region (which `composite` reports as "unchanged", hence NOT in
    /// `bands`) would otherwise be forwarded unredacted and re-expose the
    /// secret. Keeping such untouched rects active prevents that.
    ///
    /// An active rect is DROPPED when either:
    ///   - a changed band overlaps it (its pixels changed -> this batch re-OCR'd
    ///     that region, so `fresh` is authoritative for it now), or
    ///   - a fresh detection overlaps it (the same line was re-detected, possibly
    ///     shifted by a reflow -> the fresh rect supersedes the stale one).
    ///
    /// The second clause prevents stale rects from accumulating when text
    /// reflows a few pixels (zoom/scroll) so the new detection's band does not
    /// perfectly cover the old rect's position.
    ///
    /// Returns the full set to blank this batch (survivors + fresh).
    fn reconcile(
        &mut self,
        bands: &[bands::YBand],
        fresh: Vec<presidio::EntityDetection>,
    ) -> &[presidio::EntityDetection] {
        let overlaps_band = |r: &presidio::EntityDetection| {
            let (y0, y1) = (r.y, r.y + r.height);
            bands.iter().any(|b| y0 < b.y1 && b.y0 < y1)
        };
        let overlaps_fresh = |r: &presidio::EntityDetection| {
            fresh.iter().any(|f| {
                r.x < f.x + f.width
                    && f.x < r.x + r.width
                    && r.y < f.y + f.height
                    && f.y < r.y + r.height
            })
        };
        self.rects
            .retain(|r| !overlaps_band(r) && !overlaps_fresh(r));
        self.rects.extend(fresh);
        &self.rects
    }
}

struct GateShared {
    session_id: String,
    state: Mutex<GateState>,
    /// Signals the analysis task that work is pending (one stored permit,
    /// like a buffered chan of 1).
    notify: Notify,
    /// Signals close (level-triggered): cancels any in-flight analysis (the
    /// future is dropped, aborting its HTTP requests) and unblocks the task.
    cancel: CancellationToken,
    events: mpsc::UnboundedSender<GateEvent>,
    policy: GatePolicy,
    /// Per-session latency aggregator, shared with the analyzer so one window
    /// summary spans the whole pipeline (compositing here, OCR/Presidio in the
    /// analyzer, redaction here).
    metrics: Arc<LatencyAggregator>,
}

/// The hold-and-release valve. Create with [`PiiGate::spawn`]; feed
/// server->client bytes through [`ingest`](Self::ingest); terminate with
/// [`close`](Self::close).
pub struct PiiGate {
    shared: Arc<GateShared>,
    task: Mutex<Option<tokio::task::JoinHandle<()>>>,
}

impl PiiGate {
    /// Creates a gate and spawns its analysis task. `sink` receives cleared
    /// bytes (the client-bound transport); `analyzer` is the OCR+Presidio
    /// pipeline (or a test detector); terminal events arrive on the returned
    /// receiver's counterpart channel.
    pub fn spawn<W>(
        session_id: impl Into<String>,
        analyzer: Arc<dyn Analyzer>,
        sink: W,
        events: mpsc::UnboundedSender<GateEvent>,
        band_padding: usize,
        policy: GatePolicy,
        metrics: Arc<LatencyAggregator>,
    ) -> Self
    where
        W: AsyncWrite + Unpin + Send + 'static,
    {
        let session_id = session_id.into();
        let shared = Arc::new(GateShared {
            session_id: session_id.clone(),
            state: Mutex::new(GateState {
                queue: Vec::new(),
                queued_bytes: 0,
                tail: BytesMut::new(),
                parser: FastPathParser::new(),
                killed: false,
                closed: false,
            }),
            notify: Notify::new(),
            cancel: CancellationToken::new(),
            events,
            policy,
            metrics,
        });

        let task = tokio::spawn(analysis_loop(
            shared.clone(),
            analyzer,
            sink,
            DirtyBands::new(MAX_CANVAS_DIM, band_padding),
            ShadowCanvas::new(session_id),
        ));

        Self {
            shared,
            task: Mutex::new(Some(task)),
        }
    }

    /// Consumes server->client bytes. Frames complete PDUs, extracts their
    /// bitmap payloads, and queues everything for the analysis task. Never
    /// blocks on analysis.
    pub fn ingest(&self, data: &[u8]) {
        let mut st = self.shared.state.lock();
        if st.closed || st.killed {
            return;
        }

        // Fail closed on backlog overflow: analysis cannot keep up and
        // letting the backlog through unanalyzed would be the trivial bypass.
        if st.queued_bytes + st.tail.len() + data.len() > MAX_HELD_BYTES {
            let dropped = st.queued_bytes + st.tail.len() + data.len();
            st.killed = true;
            st.queue.clear();
            st.queued_bytes = 0;
            st.tail.clear();
            drop(st);
            warn!(
                sid = %self.shared.session_id,
                "piigate: analysis backlog exceeded {MAX_HELD_BYTES} bytes, failing closed and terminating session"
            );
            // Exactly-once: killed=true (set under the lock) makes every
            // subsequent ingest return before reaching this point.
            let _ = self
                .shared
                .events
                .send(GateEvent::Overload { dropped_bytes: dropped });
            self.shared.notify.notify_one();
            return;
        }

        st.tail.extend_from_slice(data);

        loop {
            let size = pdu_size(&st.tail);
            if size == 0 {
                // Unframeable or incomplete: keep buffering up to the cap.
                if st.tail.len() > MAX_UNFRAMEABLE_TAIL {
                    warn!(
                        sid = %self.shared.session_id,
                        "piigate: {} unframeable bytes, failing open",
                        st.tail.len()
                    );
                    let pdu = GatePdu {
                        data: std::mem::take(&mut st.tail).freeze(),
                        patches: Vec::new(),
                    };
                    enqueue(&mut st, pdu);
                }
                break;
            }
            if size > st.tail.len() {
                break; // incomplete PDU, wait for more bytes
            }

            // split_to is O(1) (BytesMut splits the buffer, no memmove of
            // the remaining tail) and freeze() hands the PDU its slice
            // zero-copy; the gate's hot path frames many small PDUs, so this
            // avoids both quadratic churn and a per-PDU copy.
            let data = st.tail.split_to(size);
            // Parse failures fail open: the PDU is still queued and
            // forwarded, just with no pixels to analyze.
            let patches = st.parser.parse(&data);
            enqueue(&mut st, GatePdu { data: data.freeze(), patches });
        }

        let has_work = !st.queue.is_empty();
        drop(st);
        if has_work {
            self.shared.notify.notify_one();
        }
    }

    /// Reports whether the gate terminated the session (detection or
    /// overload).
    pub fn killed(&self) -> bool {
        self.shared.state.lock().killed
    }

    #[cfg(test)]
    fn is_closed(&self) -> bool {
        self.shared.state.lock().closed
    }

    /// Shuts the gate down. Held bytes that were never analyzed are dropped
    /// — the session is ending anyway, and forwarding unanalyzed frames on
    /// shutdown would bypass the guarantee. Any in-flight analysis is
    /// cancelled immediately (its batch is dropped): shutdown liveness wins
    /// over best-effort final evidence.
    pub async fn close(&self) {
        {
            let mut st = self.shared.state.lock();
            if st.closed {
                // Still join the task below (idempotent close must not leak
                // the join handle), but do not re-clear state.
            } else {
                st.closed = true;
                st.queue.clear();
                st.queued_bytes = 0;
                st.tail.clear();
            }
        }
        self.shared.cancel.cancel();
        self.shared.notify.notify_one();
        let task = self.task.lock().take();
        if let Some(task) = task {
            let _ = task.await;
        }
    }
}

/// Backstop for an owner dropped without close(), e.g. an aborted proxy
/// task: stop the analysis task so it releases the client sink and logs its
/// summary instead of waiting forever.
impl Drop for PiiGate {
    fn drop(&mut self) {
        self.shared.cancel.cancel();
    }
}

fn enqueue(st: &mut GateState, pdu: GatePdu) {
    st.queued_bytes += pdu.size();
    st.queue.push(pdu);
}

/// The single consumer of queued PDUs: composites them into batches,
/// analyzes each batch's dirty bands, and either forwards or kills. Running
/// continuously (no ticker) means each batch is analyzed as soon as the
/// previous one finishes — analysis duration is the natural rate limit.
async fn analysis_loop<W>(
    shared: Arc<GateShared>,
    analyzer: Arc<dyn Analyzer>,
    sink: W,
    dirty: DirtyBands,
    canvas: ShadowCanvas,
) where
    W: AsyncWrite + Unpin + Send + 'static,
{
    run_analysis_loop(&shared, &*analyzer, sink, dirty, canvas).await;
    // Emit the final (partial) latency window on every exit path — kill,
    // forward failure, cancellation, or normal close — so the last few
    // seconds of measurements are never silently dropped.
    shared.metrics.flush_final();
}

async fn run_analysis_loop<W>(
    shared: &GateShared,
    analyzer: &dyn Analyzer,
    mut sink: W,
    mut dirty: DirtyBands,
    mut canvas: ShadowCanvas,
) where
    W: AsyncWrite + Unpin + Send + 'static,
{
    // Sticky PII set: detections persist across batches until a RE-OCR of their
    // screen region confirms they are gone. OCR only runs on dirty bands, so a
    // static on-screen secret stops being re-detected once its line stops
    // changing; without persistence a later repaint (scroll, restore, RDP
    // resend) could re-deliver it unredacted. Owned by the single analysis task
    // alongside `dirty`/`canvas`, so no locking is needed.
    let mut active_pii = ActivePii::default();

    loop {
        tokio::select! {
            _ = shared.notify.notified() => {}
            _ = shared.cancel.cancelled() => return,
        }

        loop {
            let pdus = {
                let mut st = shared.state.lock();
                if st.closed || st.killed || st.queue.is_empty() {
                    None
                } else {
                    st.queued_bytes = 0;
                    Some(std::mem::take(&mut st.queue))
                }
            };
            let Some(pdus) = pdus else { break };
            if !process_pdus(
                shared,
                analyzer,
                &mut sink,
                &mut dirty,
                &mut canvas,
                &mut active_pii,
                pdus,
            )
            .await
            {
                return;
            }
        }

        if shared.state.lock().closed {
            return;
        }
    }
}

/// Composites and releases the taken PDUs as one or more analyzed batches. A
/// batch is sealed before any PDU that would repaint (or touch the padded
/// text lines of) rows the current batch already dirtied — that PDU waits
/// until the intermediate state has been analyzed. Returns false when the
/// loop must exit (kill, forward failure, or cancellation).
async fn process_pdus<W>(
    shared: &GateShared,
    analyzer: &dyn Analyzer,
    sink: &mut W,
    dirty: &mut DirtyBands,
    canvas: &mut ShadowCanvas,
    active_pii: &mut ActivePii,
    pdus: Vec<GatePdu>,
) -> bool
where
    W: AsyncWrite + Unpin,
{
    let mut i = 0;
    while i < pdus.len() {
        // End-to-end batch timer: from compositing the first PDU through the
        // forward/drop decision. This is the latency the gate adds to the
        // client stream.
        let batch_started = std::time::Instant::now();

        let mut j = i;
        let mut patches_total = 0usize;
        let mut patches_changed = 0usize;
        let composite_started = std::time::Instant::now();
        while j < pdus.len() {
            if j > i && pdu_conflicts(dirty, &pdus[j]) {
                break;
            }
            for p in &pdus[j].patches {
                patches_total += 1;
                // Only a paint that actually changed pixels (or grew the
                // canvas) marks the region dirty — byte-identical RDP repaints
                // carry no new content and must not trigger a re-OCR.
                if canvas.composite(p) {
                    patches_changed += 1;
                    dirty.add_rect(p.y, p.height);
                    // Diagnostic: record the changed patch's tight geometry vs
                    // the full-canvas-width band we actually OCR for it. The
                    // aggregated ratio tells us how much 2D (horizontal) rect
                    // scoping could cut OCR pixel area before we build it.
                    shared.metrics.record_patch_geometry(
                        p.width as u32,
                        p.height as u32,
                        canvas.w as u32,
                    );
                }
            }
            j += 1;
        }
        shared.metrics.record_composite(composite_started.elapsed());
        shared
            .metrics
            .record_paints(patches_total as u64, patches_changed as u64);

        let outcome =
            analyze_and_forward(shared, analyzer, sink, dirty, canvas, active_pii, &pdus[i..j])
                .await;
        shared
            .metrics
            .record_batch(batch_started.elapsed(), outcome.forwarded_bytes, outcome.detection);
        if !outcome.proceed {
            return false;
        }
        i = j;
    }
    true
}

/// The result of analyzing and forwarding one batch.
struct BatchOutcome {
    /// Whether the analysis loop should continue (false = exit: kill, forward
    /// failure, or cancellation).
    proceed: bool,
    /// Bytes written downstream for this batch (0 when the batch was dropped
    /// or the session killed without forwarding).
    forwarded_bytes: u64,
    /// Whether this batch contained a PII detection.
    detection: bool,
}

/// Reports whether any of the PDU's patches would touch rows already dirtied
/// by the current (unanalyzed) batch.
fn pdu_conflicts(dirty: &DirtyBands, pdu: &GatePdu) -> bool {
    pdu.patches.iter().any(|p| dirty.intersects(p.y, p.height))
}

/// Analyzes the current shadow framebuffer state (if the batch dirtied
/// anything) and forwards the batch on clearance. Returns false when the
/// loop must exit.
async fn analyze_and_forward<W>(
    shared: &GateShared,
    analyzer: &dyn Analyzer,
    sink: &mut W,
    dirty: &mut DirtyBands,
    canvas: &mut ShadowCanvas,
    active_pii: &mut ActivePii,
    batch: &[GatePdu],
) -> BatchOutcome
where
    W: AsyncWrite + Unpin,
{
    let bands: Vec<bands::YBand> = dirty
        .take_and_reset()
        .into_iter()
        .filter_map(|mut b| {
            if b.y0 >= canvas.h {
                return None;
            }
            b.y1 = b.y1.min(canvas.h);
            Some(b)
        })
        .collect();

    // This batch's freshly-OCR'd detections (empty when no band was dirty).
    let mut fresh = SnapshotResult::default();
    if !bands.is_empty() {
        // Cancellation drops the analysis future (aborting its in-flight
        // HTTP requests) — a hung OCR sidecar must never wedge teardown.
        let res = tokio::select! {
            res = analyzer.analyze(&canvas.fb, canvas.w, canvas.h, &bands) => res,
            _ = shared.cancel.cancelled() => {
                return BatchOutcome { proceed: false, forwarded_bytes: 0, detection: false };
            }
        };
        match res {
            Err(e) => {
                // Fail CLOSED: an analyzer error (OCR timeout, sidecar
                // unavailable, Presidio failure) means we could NOT verify
                // this batch is free of PII. Forwarding it would leak exactly
                // when the engine is overloaded — the worst failure mode for a
                // guard. We have no OCR result to redact from either, so the
                // only safe action is to drop the held batch and terminate the
                // session. The gateway suppressed its own gate on the strength
                // of this delegation, so a silent forward here would be an
                // enforcement bypass.
                warn!(
                    sid = %shared.session_id,
                    "piigate: analysis failed, failing closed (dropping batch, terminating): {e:#}"
                );
                let already_down = {
                    let mut st = shared.state.lock();
                    let already = st.killed || st.closed;
                    st.killed = true;
                    st.queue.clear();
                    st.queued_bytes = 0;
                    st.tail.clear();
                    already
                };
                if !already_down {
                    let _ = shared.events.send(GateEvent::AnalysisError);
                }
                return BatchOutcome { proceed: false, forwarded_bytes: 0, detection: false };
            }
            Ok(res) => {
                fresh = res;
            }
        }
    }

    // Reconcile the sticky PII set with this batch's fresh OCR: rects whose band
    // was re-analyzed are replaced by the fresh result (so removed PII is
    // released and persisting PII is refreshed), while rects in bands not
    // analyzed this frame are kept. The returned slice is everything that must
    // be blanked on THIS forwarded frame — the fix for "a static secret stops
    // being redacted once its line stops changing".
    let counts = fresh.counts.clone();
    let to_blank = active_pii.reconcile(&bands, fresh.detections);

    if to_blank.is_empty() {
        // No PII anywhere on screen: forward the batch untouched.
        let batch_bytes: u64 = batch.iter().map(|p| p.data.len() as u64).sum();
        let proceed = forward_batch(shared, sink, batch).await;
        return BatchOutcome {
            proceed,
            forwarded_bytes: if proceed { batch_bytes } else { 0 },
            detection: false,
        };
    }

    // PII present (fresh and/or sticky): redact every active rect this frame.
    on_detection(shared, sink, canvas, batch, to_blank, &counts).await
}

/// Handles a detection according to the gate policy. Returns false when the
/// analysis loop must exit (Kill / RedactAndKill, or a forward failure),
/// true when it should keep running (Redact).
async fn on_detection<W>(
    shared: &GateShared,
    sink: &mut W,
    canvas: &ShadowCanvas,
    batch: &[GatePdu],
    detections: &[presidio::EntityDetection],
    counts: &std::collections::HashMap<String, i64>,
) -> BatchOutcome
where
    W: AsyncWrite + Unpin,
{
    let policy = shared.policy;

    if policy.redacts() {
        let redact_started = std::time::Instant::now();
        // Hold-and-rewrite, SELECTIVELY. For each held PDU:
        //   - A PDU whose bitmap patches do NOT overlap any detection is
        //     forwarded UNMODIFIED — this preserves the legitimate screen
        //     content (and the server's compression) and is the common case.
        //   - A PDU with a patch overlapping a detection is dropped and the
        //     overlapped regions are repainted from the shadow canvas with the
        //     PII bboxes blanked, in the negotiated color depth. The PII pixels
        //     are never delivered; everything else in the region is preserved.
        //   - A PDU carrying no patches (non-bitmap update, e.g. pointer) is
        //     forwarded unmodified.
        //
        // Repainting ONLY the PII-overlapping regions (not whole bands) keeps
        // the rewrite small: dropping every bitmap and re-emitting whole bands
        // floods the client link and can blank legitimate content.
        let dets: Vec<rewrite::Rect> = detections
            .iter()
            .map(|d| rewrite::Rect { x: d.x, y: d.y, w: d.width, h: d.height })
            .collect();
        // Negotiated depth: the incoming bitmaps' bpp. A mismatched depth is
        // rejected by the client. Default to 32 (the IronRDP web client's
        // preferred pref_bits_per_pix) if the batch carried no decodable bpp.
        let bpp = batch
            .iter()
            .flat_map(|p| p.patches.iter())
            .map(|patch| patch.bits_per_pixel)
            .find(|&b| b == 16 || b == 24 || b == 32)
            .unwrap_or(32);

        warn!(
            sid = %shared.session_id,
            "piigate: PII detected ({:?}), redacting {} region(s) and forwarding",
            counts, detections.len()
        );

        let mut wire: Vec<u8> = Vec::new();
        for p in batch {
            if p.patches.is_empty() {
                // Non-bitmap PDU (or buffering fragment): pass through in order.
                wire.extend_from_slice(&p.data);
                continue;
            }
            let overlaps = p.patches.iter().any(|patch| {
                let pr = rewrite::Rect {
                    x: patch.x,
                    y: patch.y,
                    w: patch.width,
                    h: patch.height,
                };
                dets.iter().any(|d| pr.overlaps(d))
            });
            if !overlaps {
                // No PII in this bitmap: forward it exactly as received.
                wire.extend_from_slice(&p.data);
                continue;
            }
            // PII-overlapping bitmap: drop the original and repaint each of its
            // patch regions from the canvas with the PII blanked.
            for patch in &p.patches {
                let region = rewrite::Rect {
                    x: patch.x,
                    y: patch.y,
                    w: patch.width,
                    h: patch.height,
                };
                wire.extend_from_slice(&rewrite::redact_region(
                    &canvas.fb,
                    canvas.w,
                    canvas.h,
                    region,
                    detections,
                    bpp,
                ));
            }
        }
        // Cover PII that is ALREADY on the client from prior frames. RDP sends
        // deltas: a multi-keystroke secret (e.g. an email typed character by
        // character) is forwarded in pieces BEFORE it becomes a complete,
        // detectable entity. By the time it is detected, only the latest delta
        // is in this batch — the earlier pixels are already on screen. OCR runs
        // on the full-width band from the shadow canvas, so the detection bbox
        // spans the WHOLE entity; repaint that entire bbox as black so the
        // already-delivered portion is blanked too, not just the current delta.
        for d in detections {
            let region = rewrite::Rect { x: d.x, y: d.y, w: d.width, h: d.height };
            wire.extend_from_slice(&rewrite::redact_region(
                &canvas.fb,
                canvas.w,
                canvas.h,
                region,
                std::slice::from_ref(d),
                bpp,
            ));
        }
        // Redaction (PDU rewrite + pixel blanking) is complete; the remaining
        // cost is just the downstream write, timed as part of the batch total.
        shared.metrics.record_redact(redact_started.elapsed());
        let wire_bytes = wire.len() as u64;
        if !forward_bytes(shared, sink, &wire).await {
            return BatchOutcome { proceed: false, forwarded_bytes: 0, detection: true };
        }
        let _ = shared
            .events
            .send(GateEvent::Detection(detection_snapshot(detections, counts)));

        if policy.kills_after_detection() {
            // RedactAndKill: the redacted batch is delivered, now stop.
            let mut st = shared.state.lock();
            st.killed = true;
            st.queue.clear();
            st.queued_bytes = 0;
            st.tail.clear();
            return BatchOutcome { proceed: false, forwarded_bytes: wire_bytes, detection: true };
        }
        // Redact: keep guarding.
        return BatchOutcome { proceed: true, forwarded_bytes: wire_bytes, detection: true };
    }

    // Kill: drop the held batch and terminate. Terminal-state transition
    // under the lock — if an overload (or close) already terminated the gate
    // while this analysis was in flight, do not emit a second terminal event.
    let already_down = {
        let mut st = shared.state.lock();
        let already = st.killed || st.closed;
        st.killed = true;
        st.queue.clear();
        st.queued_bytes = 0;
        st.tail.clear();
        already
    };
    if already_down {
        return BatchOutcome { proceed: false, forwarded_bytes: 0, detection: true };
    }
    warn!(
        sid = %shared.session_id,
        "piigate: PII detected ({:?}), dropping held batch and terminating session",
        counts
    );
    let _ = shared
        .events
        .send(GateEvent::Detection(detection_snapshot(detections, counts)));
    // Kill: the held batch was dropped, nothing forwarded.
    BatchOutcome { proceed: false, forwarded_bytes: 0, detection: true }
}

/// Rebuilds a [`SnapshotResult`] from the blank-list + counts for the terminal
/// `GateEvent::Detection` report (the violation sent upstream). The redaction
/// path operates on the reconciled active set, so the event reflects exactly
/// what was blanked this frame.
fn detection_snapshot(
    detections: &[presidio::EntityDetection],
    counts: &std::collections::HashMap<String, i64>,
) -> SnapshotResult {
    SnapshotResult {
        detections: detections.to_vec(),
        counts: counts.clone(),
    }
}

/// Delivers cleared PDUs downstream, coalescing them into bounded chunks
/// (PDU boundaries are preserved within the byte stream; the client
/// reassembles from arbitrary framing). A transport failure means the client
/// is gone; mark the gate closed so the loop exits.
async fn forward_batch<W>(shared: &GateShared, sink: &mut W, batch: &[GatePdu]) -> bool
where
    W: AsyncWrite + Unpin,
{
    let mut chunk: Vec<u8> = Vec::with_capacity(FORWARD_CHUNK_BYTES);
    for p in batch {
        if !chunk.is_empty()
            && chunk.len() + p.data.len() > FORWARD_CHUNK_BYTES
            && !flush(shared, sink, &mut chunk).await
        {
            return false;
        }
        chunk.extend_from_slice(&p.data);
    }
    flush(shared, sink, &mut chunk).await
}

/// Forwards a raw byte buffer downstream (used for redacted/rewritten PDUs,
/// which are synthesized rather than copied from a GatePdu). Same cancellation
/// and failure semantics as the batch path; writes bounded slices directly,
/// no intermediate copies.
async fn forward_bytes<W>(shared: &GateShared, sink: &mut W, bytes: &[u8]) -> bool
where
    W: AsyncWrite + Unpin,
{
    for chunk in bytes.chunks(FORWARD_CHUNK_BYTES) {
        if !send(shared, sink, chunk).await {
            return false;
        }
    }
    true
}

async fn flush<W>(shared: &GateShared, sink: &mut W, chunk: &mut Vec<u8>) -> bool
where
    W: AsyncWrite + Unpin,
{
    if !send(shared, sink, chunk).await {
        return false;
    }
    chunk.clear();
    true
}

/// Writes one buffer downstream with the gate's cancellation and failure
/// semantics: the cancel signal aborts a write stalled on a dead peer, and a
/// transport error marks the gate closed so the analysis loop exits.
async fn send<W>(shared: &GateShared, sink: &mut W, buf: &[u8]) -> bool
where
    W: AsyncWrite + Unpin,
{
    if buf.is_empty() {
        return true;
    }
    let write = async {
        sink.write_all(buf).await?;
        sink.flush().await
    };
    let res = tokio::select! {
        res = write => res,
        _ = shared.cancel.cancelled() => return false,
    };
    if let Err(e) = res {
        info!(sid = %shared.session_id, "piigate: forward failed, closing gate: {e}");
        shared.state.lock().closed = true;
        return false;
    }
    true
}

#[cfg(test)]
mod tests;
