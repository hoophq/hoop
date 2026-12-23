use std::str::FromStr;

use serde::{Deserialize, Deserializer, Serialize, Serializer};

#[derive(Debug, Clone, PartialEq, Eq, Hash)]
pub enum MessageType {
    SessionStarted,
    Data,
    /// Agent -> gateway: a PII guard violation (detection or overload). The
    /// payload carries entity metadata for persistence/audit; no pixels or
    /// recognized text are ever sent.
    GuardrailsViolation,
    /// Gateway -> agent: acknowledges that one violation report was accepted
    /// transactionally. The report UUID is echoed in message metadata.
    GuardrailsViolationAck,
    /// Agent -> gateway: connection-scoped capability advertisement, sent once
    /// as the first frame after the WebSocket connects. Lets the gateway know,
    /// at session-creation time, whether this agent can honor a delegated PII
    /// guard (i.e. it has both the Presidio and OCR endpoints configured) so it
    /// can fail closed with a clear error instead of breaking sessions
    /// cryptically. Carries no session id.
    Capabilities,
    /// Gateway -> agent: the gateway ended this session (its client went
    /// away). The agent ends its side of that session only. The gateway
    /// sends it only when the agent advertises `supports_session_close`.
    SessionClosed,
    Unknown,
}

// Message types str
pub const MESSAGE_TYPE_SESSION_STARTED: &str = "session_started";
pub const MESSAGE_TYPE_DATA: &str = "data";
pub const MESSAGE_TYPE_GUARDRAILS_VIOLATION: &str = "guardrails_violation";
pub const MESSAGE_TYPE_GUARDRAILS_VIOLATION_ACK: &str = "guardrails_violation_ack";
pub const MESSAGE_TYPE_CAPABILITIES: &str = "capabilities";
pub const MESSAGE_TYPE_SESSION_CLOSED: &str = "session_closed";
impl ToString for MessageType {
    fn to_string(&self) -> String {
        match self {
            MessageType::SessionStarted => MESSAGE_TYPE_SESSION_STARTED.to_string(),
            MessageType::Data => MESSAGE_TYPE_DATA.to_string(),
            MessageType::GuardrailsViolation => MESSAGE_TYPE_GUARDRAILS_VIOLATION.to_string(),
            MessageType::GuardrailsViolationAck => {
                MESSAGE_TYPE_GUARDRAILS_VIOLATION_ACK.to_string()
            }
            MessageType::Capabilities => MESSAGE_TYPE_CAPABILITIES.to_string(),
            MessageType::SessionClosed => MESSAGE_TYPE_SESSION_CLOSED.to_string(),
            MessageType::Unknown => "unknown".to_string(),
        }
    }
}

impl FromStr for MessageType {
    type Err = String;

    fn from_str(s: &str) -> Result<Self, Self::Err> {
        match s {
            MESSAGE_TYPE_SESSION_STARTED => Ok(MessageType::SessionStarted),
            MESSAGE_TYPE_DATA => Ok(MessageType::Data),
            MESSAGE_TYPE_GUARDRAILS_VIOLATION => Ok(MessageType::GuardrailsViolation),
            MESSAGE_TYPE_GUARDRAILS_VIOLATION_ACK => Ok(MessageType::GuardrailsViolationAck),
            MESSAGE_TYPE_CAPABILITIES => Ok(MessageType::Capabilities),
            MESSAGE_TYPE_SESSION_CLOSED => Ok(MessageType::SessionClosed),
            _ => Err(format!("Unknown message type: {}", s)),
        }
    }
}
impl Serialize for MessageType {
    fn serialize<S>(&self, serializer: S) -> Result<S::Ok, S::Error>
    where
        S: Serializer,
    {
        serializer.serialize_str(&self.to_string())
    }
}

impl<'de> Deserialize<'de> for MessageType {
    fn deserialize<D>(deserializer: D) -> Result<Self, D::Error>
    where
        D: Deserializer<'de>,
    {
        let s = String::deserialize(deserializer)?;
        MessageType::from_str(&s).map_err(serde::de::Error::custom)
    }
}
