// Package audit records what happened, durably enough to answer questions
// after the fact.
//
// # The scenario that justifies this
//
// A bad query lands on a production database. The DBA's first action is to
// disable the account that ran it. For that they need to know WHOSE identity
// it was, and every proxy that authenticates upstream with a shared service
// account makes that impossible.
//
// An Event therefore carries the principal alongside the statement.
// Everything else here follows from wanting that lookup to work at 3am.
//
// # Ordering and durability
//
// Sink implementations are free to buffer, but Write must not silently drop.
// A sink that cannot keep up returns an error and the caller decides. The
// gate treats a failed audit write as a policy failure, because an
// unrecorded statement is the one an attacker wants.
//
// The one exception is a best-effort COPY of a trail another sink already
// records, which must never fail a write: its failure would turn a remote
// collector's health into the database's. It drops, counts what it dropped
// and says so (MemorySink, and daemon's session events sink).
package audit

import (
	"bytes"
	"context"
	"encoding/json"
	"maps"
	"time"

	"github.com/hoophq/hoop/sidecar/inspect"
	"github.com/hoophq/hoop/sidecar/session"
)

// Kind classifies an event.
type Kind string

const (
	// KindSessionStart is emitted once when a connection is accepted.
	KindSessionStart Kind = "session_start"

	// KindSessionEnd is emitted once when it closes, carrying totals.
	KindSessionEnd Kind = "session_end"

	// KindStatement is emitted for each inspected statement, with the policy
	// verdict attached. This is the row a DBA queries.
	KindStatement Kind = "statement"

	// KindViolation is emitted when a statement is denied. It duplicates the
	// denial already visible on the KindStatement row on purpose: a security
	// team should be able to select violations without scanning every
	// statement ever run.
	KindViolation Kind = "violation"

	// KindMasked is emitted when response data was rewritten, recording what
	// was masked without recording the values.
	KindMasked Kind = "masked"

	// KindError is emitted for transport or upstream failures, so a session
	// that died mid-flight is distinguishable from one that completed.
	KindError Kind = "error"

	// KindActivity is something a session DID that is not a statement: a
	// capability admitted or refused, a terminal's geometry, a forward
	// carried or denied, a file transferred.
	//
	// It exists because SSH has capabilities with no statements in them. A
	// shell is a keystroke stream with no boundary a rule could act on, so
	// it produces nothing for KindStatement to carry — and yet an
	// unrecorded shell is a session nobody can account for. The same is
	// true of a forward, whose bytes this relay cannot read at all.
	//
	// It carries NO content, and there is no setting that would make it:
	// the attrs are flat metadata, and ADR-0015 keeps session content out
	// of v1 entirely. A record that says "alice opened a shell, 80x24, for
	// four minutes, 1.2 kB in" is a different thing from a transcript, and
	// it is the thing this kind is for.
	KindActivity Kind = "activity"
)

// Event is one audit record.
//
// Field names are snake_case and stable: they end up in JSON lines that
// someone greps a year later, and renaming one breaks their query.
type Event struct {
	// Kind classifies the record.
	Kind Kind `json:"kind"`

	// Timestamp is when it happened, UTC.
	Timestamp time.Time `json:"timestamp"`

	// SessionID ties the record to a session.
	SessionID session.ID `json:"session_id"`

	// Principal is the authenticated actor. Denormalized onto every event on
	// purpose: an audit query that needs a join to answer "who ran this" is
	// a query you will not write at 3am.
	Principal string `json:"principal"`

	// Protocol the statement came from.
	Protocol inspect.Protocol `json:"protocol,omitempty"`

	// Connection is the operator-facing resource name.
	Connection string `json:"connection,omitempty"`

	// Operation is the normalized verb.
	Operation inspect.Operation `json:"operation,omitempty"`

	// Statement is the text that was inspected. Subject to the sink's
	// redaction settings; see RedactStatements.
	Statement string `json:"statement,omitempty"`

	// Tables the statement referenced.
	Tables []string `json:"tables,omitempty"`

	// Allowed is the policy outcome. Only meaningful on KindStatement and
	// KindViolation, so MarshalJSON writes it on those kinds only.
	Allowed bool `json:"allowed"`

	// Rule identifies the policy rule that denied, when one did.
	Rule string `json:"rule,omitempty"`

	// Message is the operator-authored denial reason shown to the user.
	Message string `json:"message,omitempty"`

	// Direction says which way the bytes were travelling.
	Direction inspect.Direction `json:"direction,omitempty"`

	// MaskedEntities names what was rewritten on a KindMasked event
	// (["email", "ssn"]). The VALUES stay out on purpose: an audit log that
	// records what you masked, in the clear, has un-masked it.
	MaskedEntities []string `json:"masked_entities,omitempty"`

	// MaskedCount is how many values were rewritten.
	MaskedCount int `json:"masked_count,omitempty"`

	// Error carries a transport or upstream failure.
	Error string `json:"error,omitempty"`

	// Duration is set on KindSessionEnd.
	Duration time.Duration `json:"duration_ns,omitempty"`

	// StatementCount and DeniedCount are set on KindSessionEnd.
	StatementCount int `json:"statement_count,omitempty"`
	DeniedCount    int `json:"denied_count,omitempty"`

	// HTTP carries the request/response detail for the http protocol.
	HTTP *inspect.HTTPDetail `json:"http,omitempty"`

	// Metadata carries deployment-specific fields.
	Metadata map[string]string `json:"metadata,omitempty"`

	// redactedMessage replaces Message under RedactStatements. SinkOptions
	// clears it, so no sink stores or sends it.
	redactedMessage string
}

// SetRedactedMessage sets the text a sink that redacts statements records in
// place of Message. Empty keeps Message.
func (ev *Event) SetRedactedMessage(msg string) { ev.redactedMessage = msg }

// Sink persists events.
//
// Write is called on the connection's data path, so an implementation that
// blocks blocks the user's query. Buffer internally if the backing store is
// slow, and return an error rather than dropping when the buffer is full.
// The caller decides whether an unrecorded statement may still run. A
// best-effort copy (see the package doc) drops and returns nil instead.
//
// Implementations must be safe for concurrent use: one sink serves every
// connection in the process.
type Sink interface {
	Write(ctx context.Context, ev Event) error

	// Close flushes buffered events. It must be safe to call twice.
	Close() error
}

// StatementEvent builds a KindStatement (or KindViolation) event from a
// session, a statement and a verdict.
//
// allowed=false produces KindViolation, so a security team can select
// violations directly.
func StatementEvent(s *session.Session, stmt inspect.Statement, allowed bool, rule, message string) Event {
	kind := KindStatement
	if !allowed {
		kind = KindViolation
	}
	return Event{
		Kind:       kind,
		Timestamp:  time.Now().UTC(),
		SessionID:  s.ID,
		Principal:  s.Identity.Principal(),
		Protocol:   stmt.Protocol,
		Connection: s.Connection,
		Operation:  stmt.Operation,
		Statement:  stmt.Text,
		Tables:     stmt.Tables,
		Direction:  stmt.Direction,
		Allowed:    allowed,
		Rule:       rule,
		Message:    message,
		HTTP:       stmt.HTTP,
		Metadata:   statementMetadata(s, stmt),
	}
}

// statementMetadata merges the session's deployment fields with the codec's
// per-statement fields.
//
// Both belong on a statement record. The session says which deployment
// produced the statement; the codec says what it could and could not read.
// `sql.incomplete` names the construct that defeated the scanner and
// `mssql.login_encrypted` marks a session whose login crossed as ciphertext,
// and without either one an operator reading the trail cannot tell a fully
// inspected statement from one the relay only partly understood.
//
// The result is always a fresh map. Handing back s.Metadata would give every
// event a reference to one shared map, and the gate writes analyzer
// annotations onto the event's copy.
func statementMetadata(s *session.Session, stmt inspect.Statement) map[string]string {
	if len(s.Metadata) == 0 && len(stmt.Metadata) == 0 {
		return nil
	}
	md := make(map[string]string, len(s.Metadata)+len(stmt.Metadata))
	maps.Copy(md, s.Metadata)
	// Codec keys are namespaced (`mssql.`, `sql.`, `http.`), so a collision
	// means a deployment chose a reserved name. The codec's reading of the
	// statement in front of it is the more specific fact.
	maps.Copy(md, stmt.Metadata)
	return md
}

// MarshalJSON leaves "allowed" out of rows that carry no verdict. Written
// there, its zero value reads as a denial. omitempty on the field is wrong:
// it would drop "allowed":false from a denied statement. A reader that
// finds no key decodes false, as before.
func (e Event) MarshalJSON() ([]byte, error) {
	type plain Event
	var v any = plain(e)
	if e.Kind != KindStatement && e.Kind != KindViolation {
		// The outer field is shallower, so it hides plain.Allowed.
		v = struct {
			plain
			Allowed bool `json:"allowed,omitempty"`
		}{plain: plain(e)}
	}
	// Keep the sink's SetEscapeHTML(false): json.Marshal would turn the
	// "<" in a statement into \u003c before the sink sees the bytes.
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n")), nil
}

// SessionStartEvent builds the opening record.
func SessionStartEvent(s *session.Session) Event {
	return Event{
		Kind:       KindSessionStart,
		Timestamp:  s.StartedAt,
		SessionID:  s.ID,
		Principal:  s.Identity.Principal(),
		Protocol:   s.Protocol,
		Connection: s.Connection,
		Metadata:   s.Metadata,
	}
}

// SessionEndEvent builds the closing record with totals.
//
// It carries the session's metadata like the opening record does, and for a
// pgwire lane it is the only session-level record that can: session_start is
// written before the StartupMessage is read, so what the lane lifted from it
// reaches the trail on statements and here. Copied, like statementMetadata,
// so a buffering sink never shares the session's map.
func SessionEndEvent(s *session.Session, statements, denied int) Event {
	return Event{
		Kind:           KindSessionEnd,
		Timestamp:      time.Now().UTC(),
		SessionID:      s.ID,
		Principal:      s.Identity.Principal(),
		Protocol:       s.Protocol,
		Connection:     s.Connection,
		Duration:       s.Duration(),
		StatementCount: statements,
		DeniedCount:    denied,
		Metadata:       maps.Clone(s.Metadata),
	}
}

// ErrorEvent builds a failure record.
func ErrorEvent(s *session.Session, err error) Event {
	msg := ""
	if err != nil {
		msg = err.Error()
	}
	return Event{
		Kind:       KindError,
		Timestamp:  time.Now().UTC(),
		SessionID:  s.ID,
		Principal:  s.Identity.Principal(),
		Protocol:   s.Protocol,
		Connection: s.Connection,
		Error:      msg,
	}
}

// ActivityEvent records something a session did that is not a statement.
//
// activity names what happened ("session_close", "forward_open",
// "capability_refused") and attrs carries its flat metadata. Both come from
// the lane, because what is worth recording differs per protocol; nothing
// here interprets either.
//
// attrs is copied into Metadata rather than aliased: the caller may reuse
// its map, and a sink that buffers would otherwise write whatever the map
// said later rather than what it said here.
func ActivityEvent(s *session.Session, activity string, attrs map[string]string) Event {
	meta := make(map[string]string, len(attrs)+1)
	for k, v := range attrs {
		meta[k] = v
	}
	// The activity name rides in the metadata as well as deciding the
	// event, so one grep over the trail answers "what happened" without a
	// second field to remember.
	meta[MetadataActivity] = activity

	return Event{
		Kind:       KindActivity,
		Timestamp:  time.Now().UTC(),
		SessionID:  s.ID,
		Principal:  s.Identity.Principal(),
		Protocol:   s.Protocol,
		Connection: s.Connection,
		Metadata:   meta,
	}
}

// MetadataActivity names the metadata key carrying what a KindActivity event
// records. A stable spelling: it ends up in JSON lines someone greps a year
// later.
const MetadataActivity = "activity"

// MetadataSSHEnvValue carries the value an SSH client asked to set an
// environment variable to. The NAME is the statement's text, because that is
// what a rule matches; the value travels beside it.
//
// It is declared HERE, rather than beside the lane's other metadata keys,
// because this package has to know the key to honour SinkOptions.
// RedactStatements on it: the value is statement CONTENT in the same sense a
// SQL literal is, and a deployment that redacts statement text because
// literals embed regulated data would otherwise find the same data in a
// metadata field. contentMetadataKeys is the list, and one definition of the
// spelling is what keeps the two from drifting apart.
const MetadataSSHEnvValue = "ssh.env_value"

// contentMetadataKeys names the metadata keys whose values are statement
// content, and which SinkOptions.RedactStatements therefore fingerprints.
//
// It is deliberately short, and the line it draws is the one the rest of this
// package already draws. A resource IDENTIFIER — an HTTP path, an sftp path,
// a gRPC method — is not redacted, because an audit trail that cannot say
// WHAT was touched answers nothing. What a user typed or set is redacted,
// because that is where the regulated values live.
var contentMetadataKeys = []string{MetadataSSHEnvValue}

// MetadataAITitle and MetadataAIExplanation carry the analyzer model's title
// and reasoning. Both can quote the statement, so a sink that redacts
// statements drops them.
const (
	MetadataAITitle       = "ai_title"
	MetadataAIExplanation = "ai_explanation"
)

var proseMetadataKeys = []string{MetadataAITitle, MetadataAIExplanation}

// MaskedEvent records that response data was rewritten.
func MaskedEvent(s *session.Session, entities []string, count int) Event {
	return Event{
		Kind:           KindMasked,
		Timestamp:      time.Now().UTC(),
		SessionID:      s.ID,
		Principal:      s.Identity.Principal(),
		Protocol:       s.Protocol,
		Connection:     s.Connection,
		Direction:      inspect.FromServer,
		MaskedEntities: entities,
		MaskedCount:    count,
	}
}
