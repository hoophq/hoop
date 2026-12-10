use crate::conf;
use crate::session::Header;
use crate::ws::message::{PROTOCOL_RDP, WebSocketMessage};
use crate::ws::message_types::MessageType;
use crate::ws::proxy::start_rdp_proxy_session;
use crate::ws::session::SessionInfo;
use crate::ws::types::{ChannelMap, ProxyMap, SessionMap, WsWriter};
use anyhow::Context;
use std::sync::Arc;
use tokio::sync::mpsc::{Receiver, Sender};
use tokio_tungstenite::WebSocketStream;
use tracing::{debug, error, info, instrument, warn};
use uuid::Uuid;

use futures::{SinkExt, StreamExt};
use tokio::sync::Mutex;
use tokio_tungstenite::tungstenite::protocol::Message;

#[derive(Clone, Debug)]
pub struct MessageProcessor {
    pub ws_sender: WsWriter,
    pub sessions: SessionMap,
    pub active_proxies: ProxyMap,
    pub session_channels: ChannelMap,
    pub config_manager: conf::ConfigHandleManager,
}

impl MessageProcessor {
    pub async fn process_messages(
        self,
        mut ws_receiver: futures::stream::SplitStream<
            WebSocketStream<tokio_tungstenite::MaybeTlsStream<tokio::net::TcpStream>>,
        >,
    ) -> anyhow::Result<()> {
        info!("> Starting to receive messages from gateway...");

        while let Some(msg) = ws_receiver.next().await {
            match msg? {
                Message::Binary(data) => {
                    if let Err(e) = self.handle_binary_message(data.into()).await {
                        error!("> Error handling binary message: {}", e);
                    }
                }
                Message::Text(text) => {
                    debug!("> Text from gateway: {}", text);
                }
                Message::Close(frame) => {
                    debug!("> Gateway closed connection: {:?}", frame);
                    return Err(anyhow::anyhow!("Gateway closed connection: {:?}", frame));
                }
                Message::Ping(data) => {
                    if let Err(e) = self.handle_ping(data.into()).await {
                        error!("> Failed to respond to ping: {}", e);
                    }
                }
                Message::Pong(_) => {
                    debug!("> Pong from gateway");
                }
                Message::Frame(_) => {
                    // Handle raw frames if needed
                }
            }
        }

        // If we exit the loop, it means the stream ended unexpectedly
        error!("> WebSocket stream ended unexpectedly");
        Err(anyhow::anyhow!("WebSocket stream ended unexpectedly"))
    }

    async fn handle_binary_message(&self, data: Vec<u8>) -> anyhow::Result<()> {
        // Try to decode as WebSocketMessage first (for control messages)
        if let Ok((sid, message)) = WebSocketMessage::decode_with_header(&data) {
            // Handle different message types
            match message.message_type {
                MessageType::SessionStarted => {
                    info!(
                        "> Session {} started, processing connection info...",
                        sid
                    );
                    self.handle_session_started(sid, message).await
                }
                MessageType::Data => {
                    debug!(
                        "> Received data for session: {} ({} bytes)",
                        sid,
                        message.payload.len()
                    );
                    self.handle_rdp_data(sid, &message.payload).await
                }
                MessageType::GuardrailsViolation => {
                    // Agent -> gateway only; never expected inbound.
                    info!(
                        "> Ignoring unexpected inbound guardrails_violation for session: {}",
                        sid
                    );
                    Ok(())
                }
                MessageType::Capabilities => {
                    // Agent -> gateway only; never expected inbound.
                    info!("> Ignoring unexpected inbound capabilities frame");
                    Ok(())
                }
                MessageType::SessionClosed => {
                    if end_session(
                        sid,
                        &self.sessions,
                        &self.session_channels,
                        &self.active_proxies,
                        SESSION_CLOSE_GRACE,
                    )
                    .await
                    {
                        info!("> Session {} closed by gateway, ending its RDP proxy", sid);
                    } else {
                        debug!("> Session {} closed by gateway, no RDP proxy running", sid);
                    }
                    Ok(())
                }
                MessageType::Unknown => {
                    info!(
                        "> Unknown message type: {:#?} for session: {}",
                        message.message_type, sid
                    );
                    Ok(())
                }
            }
        } else {
            // Try to decode as raw data with header (for RDP data)
            if let Some(header) = Header::decode(&data) {
                if data.len() >= header.data_size {
                    let rdp_data = &data[header.data_size..];
                    debug!(
                        "> Received raw RDP data for session: {} ({} bytes)",
                        header.sid,
                        rdp_data.len()
                    );
                    self.handle_rdp_data(header.sid, rdp_data).await
                } else {
                    info!("> Insufficient data for payload, ignoring");
                    Ok(())
                }
            } else {
                info!("> Failed to decode message as WebSocketMessage or raw data, ignoring");
                Ok(())
            }
        }
    }

    #[instrument(level = "debug", skip(self, message))]
    async fn handle_session_started(
        &self,
        sid: Uuid,
        message: WebSocketMessage,
    ) -> anyhow::Result<()> {
        // Debug: print the metadata to see what we're receiving
        debug!(
            "> Received session_started for {} with metadata: {:?}",
            sid, message.metadata
        );

        // Check if session already exists to prevent duplicate processing
        {
            let sessions = self.sessions.read().await;
            if sessions.contains_key(&sid) {
                debug!("> Session {} already exists, ignoring duplicate", sid);
                return Ok(());
            }
        }

        let target_address = message
            .metadata
            .get("target_address")
            .context("Missing target_address")?
            .clone();
        let username = message
            .metadata
            .get("username")
            .context("Missing username")?
            .clone();

        let password = message
            .metadata
            .get("password")
            .context("Missing password")?
            .clone();

        let proxy_user = message
            .metadata
            .get("proxy_user")
            .context("Missing proxy_user")?
            .clone();

        let client_address = message
            .metadata
            .get("client_address")
            .context("Missing client_address")?
            .clone();

        // Resolve the PII guard from gateway policy (metadata) + agent env
        // (endpoints). Fail CLOSED on a delegation mismatch: if the gateway
        // delegated guarding (and therefore suppressed its own gate) but the
        // agent cannot build the guard, refuse the session rather than run it
        // unguarded — that would be a silent enforcement bypass.
        let guard = match crate::piigate::config::GuardConfig::resolve(
            &message.metadata,
            &sid.to_string(),
        ) {
            Ok(guard) => guard,
            Err(e) => {
                error!("> Refusing session {sid}: {e:#}");
                return Err(e);
            }
        };

        let session_info = SessionInfo {
            sid: sid,
            target_address,
            username,
            password,
            proxy_user,
            client_address,
            guard,
            sender: self.ws_sender.clone(),
        };

        // Store session info
        {
            let mut sessions = self.sessions.write().await;
            sessions.insert(sid, session_info);
            debug!("> Stored session {} in sessions map", sid);
        }

        // Send response
        self.send_rdp_started_response(sid).await
    }

    async fn send_rdp_started_response(&self, sid: Uuid) -> anyhow::Result<()> {
        let mut metadata = std::collections::HashMap::new();
        metadata.insert("protocol".to_string(), PROTOCOL_RDP.to_string());

        let response = WebSocketMessage::new(MessageType::SessionStarted, metadata, Vec::new());

        let response_framed = response
            .encode_with_header(sid)
            .context("Failed to encode rdp_started response")?;

        let mut sender = self.ws_sender.lock().await;
        sender
            .send(Message::Binary(response_framed.into()))
            .await
            .context("Failed to send rdp_started response")?;

        debug!(
            "> Successfully sent rdp_started response for session {}",
            sid
        );
        Ok(())
    }

    #[instrument(level = "debug")]
    async fn handle_rdp_data(&self, sid: Uuid, rdp_data: &[u8]) -> anyhow::Result<()> {
        debug!(
            "> Received RDP data for session: {} ({} bytes)",
            sid,
            rdp_data.len()
        );

        // Check if we have session info
        let sessions = self.sessions.read().await;
        let Some(session_info) = sessions.get(&sid) else {
            debug!("> Received RDP data for unknown session: {}", sid);
            return Ok(());
        };

        let session_info = session_info.clone();
        drop(sessions);

        // Get or create RDP data channel for this session
        let (tx, rx) = self.get_or_create_session_channel(sid).await;

        // Start the RDP proxy exactly once per session. The check and the
        // spawn happen under a single write lock on active_proxies so two
        // concurrent data messages for the same SID cannot both spawn a proxy
        // (the websocket receive loop is serial today, but the guard now
        // depends on a single proxy/gate per session).
        self.start_rdp_proxy_once(sid, session_info, rx).await;

        // Forward RDP data to the proxy. This loop serves every session and
        // the control frames, so it waits at most SESSION_STALL_TIMEOUT for
        // one session that stopped reading; that session is then ended.
        let sent = tokio::time::timeout(SESSION_STALL_TIMEOUT, tx.send(rdp_data.to_vec())).await;
        drop(tx);
        match sent {
            Ok(sent) => sent.map_err(|_| anyhow::anyhow!("Session channel closed")),
            Err(_) => {
                warn!(
                    "> Session {} did not read its data for {:?}, ending it",
                    sid, SESSION_STALL_TIMEOUT
                );
                end_session(
                    sid,
                    &self.sessions,
                    &self.session_channels,
                    &self.active_proxies,
                    SESSION_CLOSE_GRACE,
                )
                .await;
                // Tell the gateway, so it closes the client side too. An
                // older gateway logs the unknown frame and ignores it. The
                // send waits for the shared writer, so it runs off this loop.
                tokio::spawn(notify_session_closed(self.ws_sender.clone(), sid));
                Ok(())
            }
        }
    }

    async fn get_or_create_session_channel(
        &self,
        sid: Uuid,
    ) -> (Sender<Vec<u8>>, Arc<Mutex<Receiver<Vec<u8>>>>) {
        let mut channels = self.session_channels.write().await;

        if let Some((tx, rx)) = channels.get(&sid) {
            (tx.clone(), rx.clone())
        } else {
            let (tx, rx) = tokio::sync::mpsc::channel::<Vec<u8>>(1024);
            let rx_arc = Arc::new(Mutex::new(rx));
            channels.insert(sid, (tx.clone(), rx_arc.clone()));
            (tx, rx_arc)
        }
    }

    async fn start_rdp_proxy_once(
        &self,
        sid: Uuid,
        session_info: SessionInfo,
        rdp_data_rx: Arc<Mutex<Receiver<Vec<u8>>>>,
    ) {
        // Hold the write lock across the check and the insert so the spawn is
        // atomic with respect to other data messages for the same SID.
        let mut proxies = self.active_proxies.write().await;
        if proxies.contains_key(&sid) {
            return;
        }

        let config = self.config_manager.conf.clone();
        let ws_sender = self.ws_sender.clone();
        let active_proxies = self.active_proxies.clone();

        let proxy_task = tokio::spawn(async move {
            let result =
                start_rdp_proxy_session(session_info, ws_sender, rdp_data_rx, config).await;

            match result {
                Ok(_) => info!("> RDP proxy session completed for session {}", sid),
                Err(e) => error!("> RDP proxy session failed for session {}: {}", sid, e),
            }

            // Cleanup
            let mut proxies = active_proxies.write().await;
            proxies.remove(&sid);
            info!("> Cleaned up RDP proxy task for session {}", sid);
        });

        proxies.insert(sid, proxy_task);
        debug!("> Started RDP proxy task for session {}", sid);
    }

    async fn handle_ping(&self, data: Vec<u8>) -> anyhow::Result<()> {
        debug!("> Ping from gateway, sending pong");
        let mut sender = self.ws_sender.lock().await;
        sender
            .send(Message::Pong(data.into()))
            .await
            .context("Failed to send pong response")
    }
}

/// Tells the gateway that the agent ended a session. It waits for the shared
/// writer as long as it takes: a busy writer that recovers still delivers
/// the notice, and a dead connection fails the send, which ends this task.
async fn notify_session_closed(ws_sender: WsWriter, sid: Uuid) {
    let frame = match WebSocketMessage::new(
        MessageType::SessionClosed,
        std::collections::HashMap::new(),
        Vec::new(),
    )
    .encode_with_header(sid)
    {
        Ok(frame) => frame,
        Err(e) => {
            error!("> Failed to encode session_closed for {}: {}", sid, e);
            return;
        }
    };
    let mut sender = ws_sender.lock().await;
    match sender.send(Message::Binary(frame.into())).await {
        Ok(()) => debug!("> Told the gateway that session {} ended", sid),
        Err(e) => warn!("> Failed to tell the gateway that session {} ended: {}", sid, e),
    }
}

/// How long a proxy may take to finish its normal close path after the
/// gateway closed its session, before it is aborted.
const SESSION_CLOSE_GRACE: std::time::Duration = std::time::Duration::from_secs(5);

/// How long the websocket read loop waits for one session's full data
/// channel. Keep it below the gateway's agent write timeout (15 s).
const SESSION_STALL_TIMEOUT: std::time::Duration = std::time::Duration::from_secs(5);

/// Ends one session; other sessions keep running. Dropping the session's data
/// channel gives the proxy EOF on the client side, so the proxy runs its
/// normal close path (the PII gate closes and logs its summary) and closes
/// the target connection. A proxy still running after `grace` is aborted.
/// Returns whether a proxy was running.
async fn end_session(
    sid: Uuid,
    sessions: &SessionMap,
    session_channels: &ChannelMap,
    active_proxies: &ProxyMap,
    grace: std::time::Duration,
) -> bool {
    sessions.write().await.remove(&sid);
    session_channels.write().await.remove(&sid);
    let Some(mut task) = active_proxies.write().await.remove(&sid) else {
        return false;
    };
    tokio::spawn(async move {
        if tokio::time::timeout(grace, &mut task).await.is_err() {
            task.abort();
            warn!("> RDP proxy for session {} did not end within {:?}, aborted", sid, grace);
        }
    });
    true
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::piigate::config::GuardConfig;
    use crate::piigate::presidio::AnalysisParams;
    use crate::piigate::testpdu::tpkt_pdu;
    use crate::piigate::GatePolicy;
    use crate::proxy::Proxy;
    use crate::ws::stream::ChannelWebSocketStream;
    use std::collections::HashMap;
    use std::time::Duration;
    use tokio::io::AsyncWriteExt as _;
    use tokio::sync::{oneshot, RwLock};

    #[test]
    fn decodes_session_closed_from_gateway() {
        // Byte layout the gateway's broker.EncodeWebSocketMessage produces.
        let sid = Uuid::new_v4();
        let json = br#"{"type":"session_closed","metadata":{},"payload":""}"#;
        let mut frame = sid.as_bytes().to_vec();
        frame.extend_from_slice(&(json.len() as u32).to_be_bytes());
        frame.extend_from_slice(json);

        let (got_sid, msg) = WebSocketMessage::decode_with_header(&frame).unwrap();
        assert_eq!(got_sid, sid);
        assert_eq!(msg.message_type, MessageType::SessionClosed);
    }

    fn maps() -> (SessionMap, ChannelMap, ProxyMap) {
        (
            Arc::new(RwLock::new(HashMap::new())),
            Arc::new(RwLock::new(HashMap::new())),
            Arc::new(RwLock::new(HashMap::new())),
        )
    }

    #[tokio::test(start_paused = true)]
    async fn end_session_aborts_a_proxy_that_does_not_end() {
        let (sessions, channels, proxies) = maps();
        let (closed, kept) = (Uuid::new_v4(), Uuid::new_v4());
        // Each proxy holds a sender that is dropped only when the task is
        // aborted: its receiver then reports the abort.
        let mut aborted = HashMap::new();
        for sid in [closed, kept] {
            let (tx, rx) = tokio::sync::mpsc::channel::<Vec<u8>>(1);
            channels.write().await.insert(sid, (tx, Arc::new(Mutex::new(rx))));
            let (alive, abort_seen) = oneshot::channel::<()>();
            let task = tokio::spawn(async move {
                let _alive = alive;
                std::future::pending::<()>().await
            });
            proxies.write().await.insert(sid, task);
            aborted.insert(sid, abort_seen);
        }

        assert!(end_session(closed, &sessions, &channels, &proxies, SESSION_CLOSE_GRACE).await);
        assert!(!end_session(closed, &sessions, &channels, &proxies, SESSION_CLOSE_GRACE).await);
        assert!(!channels.read().await.contains_key(&closed));
        assert!(channels.read().await.contains_key(&kept));

        // Not aborted before the grace period ends. The yield lets the
        // waiter task start its timer at the current instant.
        tokio::task::yield_now().await;
        tokio::time::advance(SESSION_CLOSE_GRACE - Duration::from_millis(1)).await;
        let mut closed_rx = aborted.remove(&closed).unwrap();
        assert!(matches!(closed_rx.try_recv(), Err(oneshot::error::TryRecvError::Empty)));

        // Aborted once it ends; the other session's proxy keeps running.
        tokio::time::advance(Duration::from_millis(2)).await;
        assert!(closed_rx.await.is_err(), "closed session's proxy must be aborted");
        let mut kept_rx = aborted.remove(&kept).unwrap();
        assert!(matches!(kept_rx.try_recv(), Err(oneshot::error::TryRecvError::Empty)));
        assert!(proxies.read().await.contains_key(&kept));
    }

    /// A guarded session closed by the gateway ends through the normal close
    /// path, not the abort: the proxy returns, which happens only after
    /// gate.close() joined the gate's analysis task (that task logs the PII
    /// guard summary on exit), and the response forwarder ends because that
    /// task released the client sink.
    #[tokio::test]
    async fn session_closed_ends_guarded_session_gracefully() {
        let (sessions, channels, proxies) = maps();
        let sid = Uuid::new_v4();
        let (tx, rx) = tokio::sync::mpsc::channel::<Vec<u8>>(16);
        let rx = Arc::new(Mutex::new(rx));
        channels.write().await.insert(sid, (tx, rx.clone()));

        // As start_rdp_proxy_session wires it: the client side is the session
        // channel, and a forwarder drains the responses toward the gateway.
        let (response_tx, mut response_rx) = tokio::sync::mpsc::channel::<Vec<u8>>(16);
        let (first_tx, first_rx) = oneshot::channel::<usize>();
        let forwarder = tokio::spawn(async move {
            let mut first = Some(first_tx);
            while let Some(data) = response_rx.recv().await {
                if let Some(tx) = first.take() {
                    let _ = tx.send(data.len());
                }
            }
        });
        let (target, mut server) = tokio::io::duplex(64 * 1024);
        let guard = GuardConfig {
            presidio_url: "http://127.0.0.1:1".to_string(),
            ocr_url: "http://127.0.0.1:1".to_string(),
            params: AnalysisParams::default(),
            policy: GatePolicy::Redact,
        };
        let proxy = Proxy::builder()
            .transport_a(ChannelWebSocketStream::new(rx, response_tx))
            .transport_b(target)
            .guard(Some(guard))
            .session_id(sid.to_string())
            .build();
        let (ended_tx, ended_rx) = oneshot::channel::<()>();
        let task = tokio::spawn(async move {
            proxy.forward().await.unwrap();
            let _ = ended_tx.send(());
        });
        proxies.write().await.insert(sid, task);

        // A non-bitmap PDU passes the gate without OCR.
        let pdu = tpkt_pdu(&[0x01, 0x02]);
        server.write_all(&pdu).await.unwrap();
        let limit = Duration::from_secs(5);
        let forwarded = tokio::time::timeout(limit, first_rx).await.expect("pdu not forwarded");
        assert_eq!(forwarded.unwrap(), pdu.len());

        assert!(end_session(sid, &sessions, &channels, &proxies, SESSION_CLOSE_GRACE).await);
        tokio::time::timeout(limit, ended_rx)
            .await
            .expect("proxy did not end")
            .expect("proxy must end through its normal close path, not an abort");
        tokio::time::timeout(limit, forwarder)
            .await
            .expect("response forwarder must end")
            .unwrap();
        // The test's server end is still open: only the session close ended it.
        drop(server);
    }

    /// A websocket writer to a peer that collects the binary frames it gets.
    async fn ws_writer_with_peer() -> (WsWriter, tokio::sync::mpsc::UnboundedReceiver<Vec<u8>>) {
        let listener = tokio::net::TcpListener::bind("127.0.0.1:0").await.unwrap();
        let addr = listener.local_addr().unwrap();
        let (frames_tx, frames_rx) = tokio::sync::mpsc::unbounded_channel();
        tokio::spawn(async move {
            let (tcp, _) = listener.accept().await.unwrap();
            let mut ws = tokio_tungstenite::accept_async(tcp).await.unwrap();
            while let Some(Ok(msg)) = ws.next().await {
                if let Message::Binary(data) = msg {
                    let _ = frames_tx.send(data.to_vec());
                }
            }
        });
        let (ws, _) = tokio_tungstenite::connect_async(format!("ws://{addr}")).await.unwrap();
        let (sink, _stream) = ws.split();
        (Arc::new(Mutex::new(sink)), frames_rx)
    }

    async fn ws_writer() -> WsWriter {
        ws_writer_with_peer().await.0
    }

    /// When a closed session's proxy task is aborted, its response forwarder
    /// stops too: it drops the queued responses and releases the writer.
    #[tokio::test]
    async fn aborted_session_forwarder_releases_writer_and_queue() {
        let ws = ws_writer().await;
        let (tx, rx) = tokio::sync::mpsc::channel::<Vec<u8>>(4);
        let forwarder = super::super::proxy::spawn_response_forwarder(Uuid::new_v4(), ws.clone(), rx);

        let held = ws.lock().await; // the writer is stuck
        tx.send(vec![1]).await.unwrap();
        tx.send(vec![2]).await.unwrap();
        drop(forwarder); // what aborting the proxy task does

        let limit = Duration::from_secs(5);
        tokio::time::timeout(limit, tx.closed())
            .await
            .expect("forwarder must stop and drop its queued responses");
        drop(held);
        tokio::time::timeout(limit, async {
            while Arc::strong_count(&ws) > 1 {
                tokio::task::yield_now().await;
            }
        })
        .await
        .expect("forwarder must release the writer");
    }

    /// A session whose proxy stops reading cannot block the read loop that
    /// serves every session: after SESSION_STALL_TIMEOUT it is ended, other
    /// sessions keep getting their data even while the shared writer is
    /// busy, and the gateway gets session_closed once the writer is free.
    #[tokio::test(start_paused = true)]
    async fn stalled_session_is_ended_and_others_keep_flowing() {
        let (ws, mut gateway_frames) = ws_writer_with_peer().await;
        let (sessions, channels, proxies) = maps();
        let processor = MessageProcessor {
            ws_sender: ws.clone(),
            sessions: sessions.clone(),
            active_proxies: proxies.clone(),
            session_channels: channels.clone(),
            config_manager: conf::ConfigHandleManager {
                conf: Arc::new(conf::Conf {
                    hostname: "gateway.hoop".to_string(),
                    token: None,
                    tls: None,
                }),
            },
        };
        let (stalled, other) = (Uuid::new_v4(), Uuid::new_v4());
        let mut receivers = HashMap::new();
        for sid in [stalled, other] {
            sessions.write().await.insert(
                sid,
                SessionInfo {
                    sid,
                    target_address: "127.0.0.1:1".to_string(),
                    username: String::new(),
                    password: String::new(),
                    proxy_user: String::new(),
                    client_address: "127.0.0.1:2".to_string(),
                    guard: None,
                    sender: ws.clone(),
                },
            );
            let (tx, rx) = tokio::sync::mpsc::channel::<Vec<u8>>(1);
            let rx = Arc::new(Mutex::new(rx));
            channels.write().await.insert(sid, (tx, rx.clone()));
            // A proxy that never reads its channel.
            proxies.write().await.insert(sid, tokio::spawn(std::future::pending::<()>()));
            receivers.insert(sid, rx);
        }

        processor.handle_rdp_data(stalled, b"1").await.unwrap(); // fills the channel
        // A response write holds the shared writer meanwhile.
        let held = ws.lock().await;
        tokio::time::timeout(Duration::from_secs(60), processor.handle_rdp_data(stalled, b"2"))
            .await
            .expect("the read loop is blocked by a stalled session")
            .unwrap();
        assert!(!sessions.read().await.contains_key(&stalled));
        assert!(!channels.read().await.contains_key(&stalled));
        assert!(!proxies.read().await.contains_key(&stalled));

        processor.handle_rdp_data(other, b"3").await.unwrap();
        let got = receivers[&other].lock().await.recv().await;
        assert_eq!(got, Some(b"3".to_vec()));

        // The writer stays busy well past any grace period, then recovers.
        tokio::time::sleep(SESSION_CLOSE_GRACE * 4).await;
        drop(held);
        // The frame travels over a real socket: wait in real time, or the
        // paused clock skips ahead to the timeout while the socket is idle.
        tokio::time::resume();
        let frame = tokio::time::timeout(Duration::from_secs(5), gateway_frames.recv())
            .await
            .expect("the gateway got no session_closed")
            .expect("no frame reached the gateway");
        let (sid, msg) = WebSocketMessage::decode_with_header(&frame).unwrap();
        assert_eq!((sid, msg.message_type), (stalled, MessageType::SessionClosed));
    }
}
