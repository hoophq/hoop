package daemon

import (
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/hoophq/hoop/sidecar/analyzer"
	"github.com/hoophq/hoop/sidecar/audit"
	"github.com/hoophq/hoop/sidecar/inspect"
	"github.com/hoophq/hoop/sidecar/session"
)

// What a gRPC call sends the plane (ENG-1446).
//
// A grpc or spanner lane that captures payloads writes one statement for
// each message, and a masking lane one masked event for each message it
// rewrote. Sent one for one, a 250 MB stream of 64 KiB messages is 3,820
// events: the queue fills, drops what ends other sessions, and the plane's
// database grows with the message count, not with what a reader can use.
//
// So the plane gets the first sessionEventsMessagesPerCall messages of a
// call each way, and the first as many masked events, as they happen. The
// rest are counted, and sent as one summary statement per direction and one
// masked event per entity set, just before the session_end. Nothing that
// decides or explains a verdict is folded: a denial (KindViolation), the SQL
// a spanner lane read from a message, and a statement that carries
// an analyzer outcome (risk level, ai_status, review) always go as their
// own event. A call whose every message carries one is sent message by
// message: the queue bound holds it, and a full queue drops those
// statements before a session_start, a session_end or a denial. The local
// audit trail keeps every message.

const (
	// sessionEventsMessagesPerCall is how many messages of one call, each
	// way, reach the plane as their own statement, and how many masked
	// events of the call do.
	sessionEventsMessagesPerCall = 8
	// sessionEventsMaskedSets bounds the entity sets one call's masked
	// summary holds. Past it the counts go to one event with no entity,
	// which the plane files as unknown: the total stays right.
	sessionEventsMaskedSets = 32
	// metadataOmittedMessages, on a summary statement, is the number of
	// messages it stands for.
	metadataOmittedMessages = "session_events.omitted_messages"
)

// callSummary is what one call folded so far.
type callSummary struct {
	// at is the last fold, for sweepSeqs.
	at time.Time
	// messages is indexed by messageSlot.
	messages [2]omittedMessages
	// masked counts the call's masked events, sent or folded.
	masked     int
	maskedSets []maskedSet
}

// omittedMessages is the messages of one direction a call did not send.
type omittedMessages struct {
	n int
	// first is the first one without its content: the summary's template.
	first audit.Event
	last  time.Time
}

// maskedSet is the folded masked events of one entity set, summed in ev.
type maskedSet struct {
	key string
	ev  audit.Event
}

// summarize folds ev into its call's summary, or returns the summary to send
// before ev when ev ends the session. folded reports an event the caller
// must not send.
func (s *sessionEventSink) summarize(ev audit.Event) (folded bool, before []audit.Event) {
	if ev.Protocol != inspect.GRPC && ev.Protocol != inspect.Spanner {
		return false, nil
	}
	switch ev.Kind {
	case audit.KindStatement:
		slot, ok := omittableMessage(ev)
		if !ok {
			return false, nil
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		s.call(ev.SessionID).messages[slot].add(ev)
	case audit.KindMasked:
		s.mu.Lock()
		defer s.mu.Unlock()
		c := s.call(ev.SessionID)
		c.masked++
		if c.masked <= sessionEventsMessagesPerCall {
			return false, nil
		}
		c.addMasked(ev)
	case audit.KindSessionEnd:
		s.mu.Lock()
		defer s.mu.Unlock()
		c, ok := s.calls[ev.SessionID]
		if !ok {
			return false, nil
		}
		delete(s.calls, ev.SessionID)
		return false, c.events()
	default:
		return false, nil
	}
	if s.enabled.Load() {
		s.stats.Summarized++
	}
	return true, nil
}

// call returns the summary of id, created on first use. Caller holds mu.
func (s *sessionEventSink) call(id session.ID) *callSummary {
	c, ok := s.calls[id]
	if !ok {
		c = &callSummary{}
		s.calls[id] = c
	}
	c.at = time.Now()
	return c
}

// omittableMessage reports a statement for one message past the first
// sessionEventsMessagesPerCall of its direction, and that direction's slot.
// Only a statement that says nothing but "this message passed" qualifies.
func omittableMessage(ev audit.Event) (slot int, ok bool) {
	// OpCall is the generic message statement; the SQL a spanner lane read
	// from a message carries its own operation.
	if ev.Operation != inspect.OpCall {
		return 0, false
	}
	md := ev.Metadata
	// The plane files analyzer decisions and reviews from these, and its
	// trail shows what the analyzer did with each message: a skipped or
	// unavailable evaluation is an outcome as much as a risk level is.
	for _, k := range analyzerOutcomeKeys {
		if md[k] != "" {
			return 0, false
		}
	}
	index, err := strconv.Atoi(md[inspect.MetadataGRPCMessageIndex])
	if err != nil || index <= sessionEventsMessagesPerCall {
		return 0, false
	}
	switch ev.Direction {
	case inspect.FromClient:
		return 0, true
	case inspect.FromServer:
		return 1, true
	}
	return 0, false
}

// analyzerOutcomeKeys are the metadata keys that keep a statement out of
// omittableMessage: the analyzer or a review set one of them on it.
var analyzerOutcomeKeys = [...]string{
	analyzer.MetadataRiskLevel,
	analyzer.MetadataAIStatus,
	analyzer.MetadataReviewID,
	analyzer.MetadataHandoffDecision,
	analyzer.MetadataApprovalDecision,
}

func (m *omittedMessages) add(ev audit.Event) {
	if m.n == 0 {
		// The rendered message goes: only the first line, the method
		// path, stays in the template.
		ev.Statement, _, _ = strings.Cut(ev.Statement, "\n")
		if ev.HTTP != nil {
			h := *ev.HTTP
			h.Body, h.BodyTruncated = "", false
			ev.HTTP = &h
		}
		ev.Metadata = maps.Clone(ev.Metadata)
		if ev.Metadata == nil {
			ev.Metadata = map[string]string{}
		}
		delete(ev.Metadata, inspect.MetadataGRPCMessageIndex)
		m.first = ev
	}
	m.n++
	m.last = ev.Timestamp
}

func (c *callSummary) addMasked(ev audit.Event) {
	key := maskedSetKey(ev.MaskedEntities)
	if c.foldMasked(key, ev) {
		return
	}
	if len(c.maskedSets) >= sessionEventsMaskedSets {
		key, ev.MaskedEntities = "", nil
		if c.foldMasked(key, ev) {
			return
		}
	}
	ev.MaskedEntities = slices.Clone(ev.MaskedEntities)
	c.maskedSets = append(c.maskedSets, maskedSet{key: key, ev: ev})
}

// foldMasked adds ev to the set named key and reports whether it found one.
func (c *callSummary) foldMasked(key string, ev audit.Event) bool {
	for i := range c.maskedSets {
		if c.maskedSets[i].key == key {
			c.maskedSets[i].ev.MaskedCount += ev.MaskedCount
			c.maskedSets[i].ev.Timestamp = ev.Timestamp
			return true
		}
	}
	return false
}

// maskedSetKey names an entity set whatever its order and repeats, as the
// plane files it.
func maskedSetKey(entities []string) string {
	if len(entities) < 2 {
		return strings.Join(entities, "+")
	}
	sorted := slices.Clone(entities)
	slices.Sort(sorted)
	return strings.Join(slices.Compact(sorted), "+")
}

// events is the summary to send before the session_end.
func (c *callSummary) events() []audit.Event {
	var out []audit.Event
	for _, m := range c.messages {
		if m.n == 0 {
			continue
		}
		ev := m.first
		ev.Timestamp = m.last
		word := "request"
		if ev.Direction == inspect.FromServer {
			word = "response"
		}
		ev.Statement = fmt.Sprintf("%s\n(%d more %s messages after the first %d; the sidecar audit trail has each one)",
			ev.Statement, m.n, word, sessionEventsMessagesPerCall)
		ev.Metadata[metadataOmittedMessages] = strconv.Itoa(m.n)
		out = append(out, ev)
	}
	for _, set := range c.maskedSets {
		out = append(out, set.ev)
	}
	return out
}
