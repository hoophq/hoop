// Package policy turns an inspected Statement into an allow/deny verdict.
//
// Two evaluators ship here, and they layer:
//
//   - Rules: a local, dependency-free matcher (deny-words, regex, operation
//     and table allow/deny lists). Microseconds, no network, so it is safe on
//     the data path. Use it for the coarse "never, under any circumstances"
//     rules.
//   - OPA: a client for Open Policy Agent's Data API. Use it for policy an
//     InfoSec team already owns in Rego.
//
// # Deny messages reach the user
//
// Envoy's RBAC network filter denies by dropping the connection. The developer
// sees "connection reset" and files a ticket. Every deny path here carries an
// operator-authored Message, and the caller must surface it in the protocol's
// own error frame (a Postgres ErrorResponse, a MySQL ERR packet) so the user
// reads the reason and fixes it themselves.
//
// # Fail-closed
//
// Both evaluators fail closed on error by default: if OPA is unreachable or a
// rule cannot compile, the verdict is Deny with a diagnostic Message. Set
// FailOpen to invert that where availability outranks enforcement. Neither
// evaluator has a third mode.
package policy

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/hoophq/hoop/sidecar/inspect"
	"github.com/hoophq/hoop/sidecar/telemetry"
)

// Verdict is the outcome of evaluating one statement.
type Verdict struct {
	// Denied is the decision. False means the statement may proceed.
	Denied bool

	// Message reaches the end user when Denied. The operator authors it
	// where a rule supplies one, so it can name the actual constraint
	// ("destructive statements are not permitted on appdb") rather than
	// leaking rule internals.
	Message string

	// Detail reaches the end user after Message when Denied. The audit
	// trail never records it.
	Detail string

	// RedactedMessage replaces Message in a sink that redacts statements,
	// because Message is model text that can quote a value. Empty keeps
	// Message.
	RedactedMessage string

	// Rule identifies which rule produced a denial, for audit correlation.
	// Empty on allow.
	Rule string

	// Source names the KIND of evaluator that denied, from a fixed
	// vocabulary: a local rule's MatchType ("operation", "pattern_match",
	// "pii", ...), SourceOPA, SourceAnalyzer, or a gate-level refusal. It
	// exists for counting denials by kind without carrying Rule, which is
	// operator-written text, out of the process. Empty on allow.
	Source string

	// Err holds the failure when evaluation itself broke (OPA unreachable,
	// bad regex). Denied reflects the fail-open/fail-closed choice; Err
	// records the cause.
	Err error

	// Annotations carry evaluator-specific facts for the audit record.
	// They never affect the decision: Denied is the whole of that.
	//
	// The field exists because the AI analyzer produces something no other
	// evaluator does: a risk level that is worth recording on an ALLOWED
	// statement. Widening Denied into a severity would change every
	// evaluator; a side channel the gate copies onto the event does not.
	//
	// Keys must be a small fixed vocabulary, because audit.SinkOptions
	// redaction does not reach Event.Metadata: anything put here bypasses
	// redact_statements and lands in the trail verbatim. Never put a value
	// the statement contained here.
	Annotations map[string]string

	// Review is set on a denial that names a human review, so a protocol
	// with structured fields (HTTP headers, gRPC trailers) can carry the
	// id and status a client acts on without parsing Message. On an allow
	// it is set only when Review.Reserved: the gate settles that approval
	// once the upstream answers. Nil on every other verdict.
	Review *Review

	// Credential is the pool entry an OPA decision named beside allow, for
	// a lane that asks its policy which upstream credential a login gets.
	// Set only on an allow from OPA; every other evaluator leaves it empty
	// and only a caller that asked reads it.
	Credential string

	// CredentialValue is the value an OPA decision gave for Credential, for
	// a pool entry whose source is the decision. It prints as a mark; only
	// the credential selector reveals it.
	CredentialValue Secret
}

// Review is the review a denied statement waits on, or the one that ended
// it.
type Review struct {
	// ID is the review's id. Never empty.
	ID string

	// Status is the backend's own word (PENDING, REJECTED, ...), or empty
	// when the sidecar could not learn it.
	Status string

	// Return is true when the client was denied at once to resend the
	// identical statement after approval, rather than held on its
	// connection.
	Return bool

	// Reserved is true on an allow whose approval the backend reserved
	// rather than spent: the gate reports the upstream's answer, which
	// spends the approval or gives it back.
	Reserved bool
}

// Allow is the zero verdict.
func Allow() Verdict { return Verdict{} }

// Evaluator kinds a Verdict.Source can name, beside the MatchType values a
// local rule reports. The gate adds its own for refusals no evaluator made.
const (
	SourceOPA      = "opa"
	SourceAnalyzer = "analyzer"

	// SourceBigQuery is a refusal over a query's dry run, and the key of
	// its finding (package bigquery).
	SourceBigQuery = "bigquery"

	// SourceReview is a Chain refusal over the review step itself, such as
	// two producers asking for one statement.
	SourceReview = "review"
)

// Deny builds a denial carrying a user-facing message. The caller sets
// Source; DenyRule does it for a local rule.
func Deny(rule, msg string) Verdict {
	return Verdict{Denied: true, Message: msg, Rule: rule}
}

// DenyRule is Deny for a local rule: the rule's type is the source.
func DenyRule(rule Rule, msg string) Verdict {
	return Verdict{Denied: true, Message: msg, Rule: rule.Name, Source: string(rule.Type)}
}

// DenialText is a denial's message and detail on one line, for an error
// frame with one text field.
func DenialText(message, detail string) string {
	switch {
	case detail == "":
		return message
	case message == "":
		return detail
	}
	return message + ": " + detail
}

// Evaluator produces a verdict for a statement. Rules and OPAClient both
// implement it, and Chain composes them.
type Evaluator interface {
	Evaluate(stmt inspect.Statement) Verdict
}

// EvalContext threads facts between the evaluators in one Chain run.
//
// It exists because an evaluator that establishes a fact and an evaluator
// that decides what the fact means are usually not the same one. A PII
// scanner knows which entity classes a statement carries; a model knows how
// risky it looks; neither should also be the thing that rules on it, because
// the ruling depends on the actor, the hour and the table, and that belongs
// in one policy rather than scattered across YAML.
//
// Nothing here knows what a producer is. A producer writes a Finding, a later
// evaluator reads it, and this struct is the whole of the hop between them.
type EvalContext struct {
	// Annotations are the merged annotations of every evaluator that has
	// already run, under the same vocabulary and the same merge rules as
	// the Annotations on the returned Verdict. It is the same map.
	//
	// This is the AUDIT channel: flat strings, one fixed vocabulary, copied
	// verbatim onto the event. Findings is the policy channel. Keeping them
	// apart is what stops the trail's shape from dictating what a policy
	// can be told.
	Annotations map[string]string

	// Findings are what producers established, keyed by Source.
	//
	// One entry per source. A source with several rules on one lane folds
	// its own findings, because only that source knows whether two of its
	// verdicts combine by taking the worst, the union or the last: see
	// Finding.Merge for the default and AddFinding for the seam.
	Findings map[string]Finding

	// Requested records which sources a policy asked to run, by Source.
	//
	// Three-valued per source, which is why it is a map of bool rather than
	// a set. Absent is "no opinion": the producer's own configuration
	// decides, which is what every lane did before a gate existed. True
	// runs it regardless. False vetoes a run its configuration would have
	// made, so a policy taking the decision over can take all of it rather
	// than only widening it.
	Requested map[string]bool

	// SkipResponses records sources that, deciding a FromClient statement,
	// declared no interest in the response side of the exchange it opens.
	// Keyed by Source; present means declined.
	//
	// It is the one field here about statements OTHER than the current
	// one, which is why it is not folded into Requested: a request's
	// context is gone by the time its responses arrive. The caller that
	// owns the exchange (the gate) carries it across and seeds it back as
	// Requested[source] = false on each response statement, where the
	// source reads it like any other veto. Nothing in this package holds
	// state between statements; the hop is the caller's.
	SkipResponses map[string]bool

	// ResponseMasks are masks an evaluator applies to the response of the
	// current statement only: the AI analyzer's per-statement data masking
	// (ENG-662). Like SkipResponses, the hop to the response is the
	// caller's. The gate reads them after an allow; it never adds them to
	// the lane's masker, which every statement shares.
	ResponseMasks []ResponseMask

	// Context carries per-connection facts an evaluator may need: the
	// authenticated user, the connection name, a correlation id.
	//
	// It rides here rather than on the evaluator because one OPAClient is
	// shared by every connection on a lane, and a chain may hold two of
	// them. Copying the client per statement to stamp a user on it scales
	// with neither.
	Context map[string]string

	// ConnCtx is the context of the connection the statement arrived on, and
	// ends when the connection does. Nil means there is none to watch.
	//
	// A field rather than an argument because Evaluator takes none and
	// this struct already lives for exactly one statement. The analyzer's
	// hold reads it, so a wait for a human ends with the connection.
	ConnCtx context.Context

	// Telemetry times each evaluator and the review hold, when the lane
	// exports telemetry. Nil records nothing, which is every lane without
	// a telemetry block and every test. Set by the caller that owns the
	// statement (the gate), read only by Chain: an evaluator reports
	// nothing itself, it is measured from outside.
	Telemetry telemetry.StageRecorder

	// DecisionRequired names a producer that deferred a statement its own
	// lane denies on failure. The decide phase then forwards it only on an
	// explicit decision, whatever its fail_open says.
	DecisionRequired string

	// ResourceCheck is nil when the lane's codec has no check.
	ResourceCheck ResourceChecker

	// Replayer is nil when the lane's codec cannot repeat a request.
	Replayer Replayer

	// Conn is what evaluators keep for the connection between its
	// statements. Nil keeps nothing.
	Conn *ConnState

	// review is the hold a producer asked for, run by the outermost Chain
	// after every evaluator allowed (ADR-0030). depth is how many Chains
	// are evaluating on this context; only the outermost runs the review,
	// so a nested chain cannot run it before a decision placed after it.
	// requests counts every ask: more than one denies, see RequestReview.
	review   *ReviewRequest
	requests int
	depth    int
}

// ReviewRequest asks that a human release the statement before it runs.
//
// A producer records it instead of filing at once, because filing pages
// approvers and a hold spends the approval: both must wait until nothing
// placed after the producer can still deny.
type ReviewRequest struct {
	// Mode and ModeSource reach the decide phase as input.review.
	Mode       string
	ModeSource string

	// Resolve files the review and waits on it. Its verdict is the
	// statement's.
	Resolve func() Verdict
}

// RequestReview records r for the outermost Chain to run last. False means
// no Chain owns this context: the caller then resolves r itself, as the only
// safe order left to it.
//
// A second ask is accepted and denies the statement at the chain's end, with
// nothing filed. Holding it in place would file and spend an approval before
// a later decision could deny, and running both reviews in turn would spend
// the first approval before the second could be rejected.
func (e *EvalContext) RequestReview(r ReviewRequest) bool {
	if e == nil || e.depth == 0 {
		return false
	}
	e.requests++
	if e.review == nil {
		e.review = &r
	}
	return true
}

// PendingReview returns the review a producer asked for, if any.
func (e *EvalContext) PendingReview() (ReviewRequest, bool) {
	if e == nil || e.review == nil {
		return ReviewRequest{}, false
	}
	return *e.review, true
}

// Finding is one producer's contribution to a decision it does not make.
//
// The shape is deliberately thin. Source and Status are this package's
// business because a reader has to be able to tell "the scanner found
// nothing" from "the scanner did not run" without knowing what a scanner is.
// Values belongs entirely to the producer: policy neither reads it nor
// validates it, which is what keeps a new producer from costing a line here.
type Finding struct {
	// Source names the producer, and is the key a policy addresses it by.
	// Stable: it is part of the input document, so renaming one breaks
	// somebody's Rego.
	Source string `json:"-"`

	// Rule names the configured rule that produced this, for correlation
	// with the audit trail and for a policy that wants per-rule treatment.
	Rule string `json:"rule,omitempty"`

	// Status is one of the Finding* constants. Always set.
	Status string `json:"status"`

	// Reason narrows a Status with a token from the producer's documented
	// set: which budget, which limit, or model_refused. A policy may match it.
	//
	// NOT omitempty, deliberately. An undefined reference makes the whole
	// Rego rule undefined, so `sprintf("...", [f.reason])` inside a
	// fail-closed rule silently deletes that rule when the key is absent;
	// the exact statement it was written to refuse then sails through. One
	// empty string per finding in a decision log is the cheaper problem.
	Reason string `json:"reason"`

	// Values is the producer's own payload, serialized into the input
	// document as-is.
	//
	// It must hold only facts ABOUT the statement, never content FROM it.
	// A policy engine's decision log is a copy of everything sent to it, so
	// "the statement carries a taxpayer id" belongs here and the id does
	// not.
	//
	// Absent when the producer established nothing, which is why a policy
	// guards on Status before reading it rather than testing a value and
	// reading the absence as a negative.
	Values map[string]any `json:"values,omitempty"`
}

// Statuses a Finding can carry. A policy keys on these, so they are a public
// contract in the same way the input document's field names are.
const (
	// FindingOK means the producer ran and its Values are authoritative.
	FindingOK = "ok"

	// FindingCached means the same, from a cache rather than a fresh run.
	// Separate from ok so an operator can watch a hit rate, and equivalent
	// to it for every policy purpose.
	FindingCached = "cached"

	// FindingSkipped means the producer chose not to run: nothing matched
	// its trigger, or a policy vetoed it.
	FindingSkipped = "skipped"

	// FindingUnavailable means the producer could not run for a reason that
	// is not a failure: a spent budget, a refusal to transmit.
	FindingUnavailable = "unavailable"

	// FindingError means the producer tried and broke.
	FindingError = "error"
)

// FindingRank orders statuses by how little the producer established.
//
// Exported because every producer that can emit two findings for one
// statement needs the same "most degraded wins" fold, and a second copy of
// this ordering is how one of them ends up reporting healthy through an
// outage. An unrecognized status ranks zero so it never displaces a real one.
func FindingRank(status string) int {
	switch status {
	case FindingError:
		return 4
	case FindingUnavailable:
		return 3
	case FindingSkipped:
		return 2
	case FindingCached, FindingOK:
		return 1
	}
	return 0
}

// Answered reports whether the producer established its Values.
//
// The question a policy asks most, and the one it most often gets wrong by
// testing a value instead: an absent value means "found nothing", "never
// ran", "budget spent" and "provider down" all at once.
func (f Finding) Answered() bool {
	return f.Status == FindingOK || f.Status == FindingCached
}

// Merge folds other into f, keeping the more degraded status and preferring
// the answered side's Values.
//
// It is the default a producer gets by calling AddFinding, and it is only a
// default: a producer whose two rules combine differently (a union of entity
// classes, a highest risk level) folds them itself and writes the result.
func (f Finding) Merge(other Finding) Finding {
	if FindingRank(other.Status) > FindingRank(f.Status) {
		// The degraded side wins the status, but must not erase values
		// the answered side established.
		out := other
		if !other.Answered() && f.Answered() {
			out.Values = f.Values
			out.Rule = f.Rule
		}
		return out
	}
	if !f.Answered() && other.Answered() {
		f.Values = other.Values
		f.Rule = other.Rule
	}
	return f
}

// AddFinding records f, folding it into any finding already present for the
// same Source with Finding.Merge.
//
// A producer that needs different combining semantics reads Findings[source]
// itself, folds, and calls this with the result.
func (e *EvalContext) AddFinding(f Finding) {
	if e.Findings == nil {
		e.Findings = make(map[string]Finding, 2)
	}
	if prev, ok := e.Findings[f.Source]; ok {
		f = prev.Merge(f)
	}
	e.Findings[f.Source] = f
}

// Finding returns what a source established, and whether it reported at all.
func (e *EvalContext) Finding(source string) (Finding, bool) {
	if e == nil {
		return Finding{}, false
	}
	f, ok := e.Findings[source]
	return f, ok
}

// WantsRun reports whether a policy asked for source to run, and whether it
// expressed any opinion at all. A producer with no opinion against it falls
// back to its own configuration.
func (e *EvalContext) WantsRun(source string) (want, stated bool) {
	if e == nil {
		return false, false
	}
	want, stated = e.Requested[source]
	return want, stated
}

// DeclineResponses records that source wants no say over the response side
// of the exchange the current statement opens. See SkipResponses.
func (e *EvalContext) DeclineResponses(source string) {
	if e.SkipResponses == nil {
		e.SkipResponses = make(map[string]bool, 1)
	}
	e.SkipResponses[source] = true
}

// ResponseMask rewrites values in the response to one statement. It has the
// method set of gate.Masker, which this package cannot import, so any masker
// the gate takes satisfies it.
type ResponseMask interface {
	Mask(data []byte) (out []byte, entities []string, count int)
	MaskCell(column string, value []byte) (out []byte, entities []string, count int)
}

// MaskResponse asks the caller that owns the exchange (the gate) to apply m
// to the response of the current statement, and to no other. The gate
// ignores it when the statement is denied, and denies the statement when it
// cannot tie a response to it. See ResponseMasks.
func (e *EvalContext) MaskResponse(m ResponseMask) {
	if e == nil || m == nil {
		return
	}
	e.ResponseMasks = append(e.ResponseMasks, m)
}

// ContextualEvaluator is an Evaluator that reads what earlier evaluators in
// the Chain established, and may write back for later ones.
//
// Optional: Chain calls EvaluateWith where it is implemented and Evaluate
// everywhere else, so Evaluator stays a one-method interface and Rules never
// has to know a context exists.
type ContextualEvaluator interface {
	Evaluator

	// EvaluateWith evaluates against a context the Chain owns. An
	// implementation must not retain ec: it lives for one statement.
	EvaluateWith(stmt inspect.Statement, ec *EvalContext) Verdict
}

// --- local rules ---------------------------------------------------------

// MatchType selects how a Rule matches.
type MatchType string

const (
	// MatchDenyWords denies when the statement text contains any of Words,
	// case-insensitively. This is the blunt instrument: "no DROP, ever".
	MatchDenyWords MatchType = "deny_words_list"

	// MatchPattern denies when Pattern matches the statement text.
	MatchPattern MatchType = "pattern_match"

	// MatchOperation denies when the normalized operation is in Operations.
	// Prefer this over deny-words for verbs: it is immune to a DELETE hiding
	// in a string literal or a comment, because Operation comes from the
	// classifier, which strips both.
	MatchOperation MatchType = "operation"

	// MatchTable denies when the statement references any table in Tables.
	// Because Tables is best-effort (see inspect.ClassifySQL), a rule of
	// this type also denies when RequireTableMatch is set and no tables could
	// be extracted: "we could not tell" reads as unsafe.
	MatchTable MatchType = "table"

	// MatchAIAnalysis sends the statement to a language model and denies
	// according to the risk it reports.
	//
	// It is the only rule type Rules does NOT evaluate. The sidecar lifts
	// rules of this type out of the set before building Rules and turns
	// each one into an analyzer.Evaluator appended after the local rules
	// and OPA, so a statement a free rule already denies never reaches a
	// paid classifier. Rules rejects one that reaches it, because a rule
	// that parses and never fires is the failure this package refuses
	// everywhere else.
	MatchAIAnalysis MatchType = "ai_analysis"
)

// RuleTypes lists every rule type newRules constructs, in a stable order. A
// sidecar reports them to its control plane, which then refuses to bind a
// rule of any other type to it, so this list and the switch in newRules must
// agree; TestRuleTypesMatchNewRules holds them together.
func RuleTypes() []MatchType {
	return []MatchType{
		MatchDenyWords, MatchPattern, MatchOperation, MatchTable, MatchPII,
		MatchAIAnalysis, MatchHTTPResource, MatchHTTPStatus, MatchHTTPHeader,
		MatchGRPCStatus, MatchMetadata, MatchProcedure, MatchMCPTool,
		MatchMCPResource, MatchMCPPrompt,
	}
}

// AITrigger narrows which statements an ai_analysis rule sends to a model.
//
// It is declared here rather than in the analyzer package so the config
// schema has one home: a Rule is what the YAML decodes into, and a trigger
// living elsewhere would mean two packages owning one config block.
type AITrigger struct {
	// Operations matches the statement's normalized verb.
	Operations []inspect.Operation `json:"operations,omitempty"`

	// Tables matches any referenced table. Because Tables is best effort, a
	// statement whose tables could not be determined does NOT match; key a
	// load-bearing trigger on operations.
	Tables []string `json:"tables,omitempty"`

	// Resources matches an HTTP resource glob, using the same matcher an
	// http_resource rule uses.
	Resources []string `json:"resources,omitempty"`

	// Any matches a statement that meets EVERY field one item names. The
	// flat lists above OR each value, so "patch, under /api only" could
	// not be written with them (ADR-0030). Items OR with each other and
	// with the flat lists.
	Any []AITriggerItem `json:"any,omitempty" cap:"analyzer_trigger_items"`

	// Exclude drops a statement that meets every field one item names,
	// whatever matched it above.
	Exclude []AITriggerItem `json:"exclude,omitempty" cap:"analyzer_trigger_items"`
}

// AITriggerItem is one condition of AITrigger.Any or AITrigger.Exclude. Every
// field it names must match; a field it leaves empty is not checked.
type AITriggerItem struct {
	Operations []inspect.Operation `json:"operations,omitempty"`
	Tables     []string            `json:"tables,omitempty"`
	Resources  []string            `json:"resources,omitempty"`
}

// IsZero reports whether the item names no field. Such an item would match
// every statement by checking nothing, so a config carrying one is refused.
func (i AITriggerItem) IsZero() bool {
	return len(i.Operations) == 0 && len(i.Tables) == 0 && len(i.Resources) == 0
}

// IsZero reports whether the trigger names nothing that selects a statement.
// Exclude alone selects nothing: it only narrows what something else
// selected, so a trigger carrying only Exclude is zero here.
func (t *AITrigger) IsZero() bool {
	return t == nil || (len(t.Operations) == 0 && len(t.Tables) == 0 &&
		len(t.Resources) == 0 && len(t.Any) == 0)
}

// Rule is one local matcher.
type Rule struct {
	// Name identifies the rule in Verdict.Rule and in audit output.
	Name string `json:"name,omitempty"`

	// Type selects the matching strategy.
	Type MatchType `json:"type,omitempty"`

	// Words for MatchDenyWords.
	Words []string `json:"words,omitempty"`

	// Pattern for MatchPattern, an RE2 regular expression.
	Pattern string `json:"pattern_regex,omitempty"`

	// Operations is the matcher for MatchOperation, and a SCOPE for every
	// other rule type: a rule that names operations is evaluated only
	// against statements carrying one of them.
	//
	// The scope is what makes one rule set usable on a lane whose
	// statements carry different KINDS of text. An SSH lane is the case:
	// exec_line's text is a command, env_set's is a variable name, and
	// every sftp_*'s is a path, so a pattern written for one of them has to
	// say which (ADR-0015).
	Operations []inspect.Operation `json:"operations,omitempty"`

	// Tables for MatchTable, compared lowercased. A bare name matches any
	// schema qualification: "customers" matches "public.customers".
	Tables []string `json:"tables,omitempty"`

	// RequireTableMatch makes a MatchTable rule also deny statements whose
	// tables could not be determined. Set it when the rule protects something
	// that must never be touched, and accept the false positives.
	RequireTableMatch bool `json:"require_table_match,omitempty"`

	// Procedures for MatchProcedure: the stored procedures the rule names,
	// in any spelling (`get_secrets`, `dbo.get_secrets`, `[dbo].[x]`).
	// Each matches the trailing parts of the called name, so a bare name
	// matches any schema qualification, as Tables does.
	Procedures []string `json:"procedures,omitempty" cap:"rule_procedures"`

	// Access narrows a MatchTable rule to "write" or "read". Empty matches
	// either, which is what every rule written before the split meant.
	//
	// It is the difference between "nothing writes to customers" and
	// "nothing mentions customers". Without it, a rule protecting a table
	// fires on `INSERT INTO staging SELECT * FROM customers`, which only
	// reads it, and operators learn to widen the rule until it protects
	// nothing.
	Access string `json:"access,omitempty"`

	// Message reaches the user on denial. Leave it empty and the rule falls
	// back to a generated message naming only the rule and the operation;
	// set it.
	Message string `json:"message,omitempty"`

	// Action is what a match does. Empty denies, which is what every rule
	// did before producers could report, and stays the default so a config
	// written against the old behavior means the same thing.
	//
	// ActionDefer reports the match as a Finding and lets a later evaluator
	// rule on it. The MATCHING stays here (microseconds, no network, a
	// regex the local engine already compiled) and only the DETERMINATION
	// moves. That split is the point: rewriting `deny_words_list` as Rego
	// over input.statement duplicates the matcher, while deferring keeps
	// one matcher and one decision-maker.
	//
	// Deferring does not stop the rule set. First match wins applies to
	// DENIALS; a deferring rule records and evaluation continues, so a
	// later hard rule still denies and a policy sees every match. The
	// exception is Rules.DenyDeferred, which turns a deferring match into
	// a denial and therefore into a stop.
	//
	// Not valid on ai_analysis, which expresses the same thing per risk
	// level through high/medium/low.
	Action string `json:"action,omitempty"`

	// Entities for MatchPII, naming the classes a Scanner must not find.
	Entities []string `json:"entities,omitempty"`

	// Trigger narrows which statements a MatchAIAnalysis rule classifies.
	// A rule with an empty trigger classifies EVERYTHING on an ungated
	// lane (the resolved lane carries a startup note naming the cost) and
	// leaves a gate-phase policy in charge on a gated one.
	Trigger *AITrigger `json:"trigger,omitempty"`

	// HighRisk, MediumRisk and LowRisk map a MatchAIAnalysis verdict onto
	// an action: allow, warn or block. An unset level defaults to allow, so
	// an operator opts into blocking a tier by naming it.
	HighRisk   string `json:"high,omitempty"`
	MediumRisk string `json:"medium,omitempty"`
	LowRisk    string `json:"low,omitempty"`

	// Prompt replaces the analyzer's default risk guidance for this rule.
	//
	// Per rule rather than per process, because what counts as risky is a
	// property of what a rule protects: a customer ledger and an orders API
	// want different wording, and both can sit in one config. This is also
	// the only place protocol-specific wording belongs: analyzer.prompt
	// reaches every lane, so SQL advice written there follows an HTTP
	// statement to the model. Empty inherits analyzer.prompt, and an empty
	// analyzer.prompt uses the built-in guidance, which covers both
	// protocols.
	//
	// It replaces the GUIDANCE only. The output contract (call exactly one
	// tool, never quote a literal value from the statement) is appended
	// after it and cannot be removed, because a title repeating the
	// identifier it objected to has published that identifier into the
	// audit trail.
	Prompt string `json:"prompt,omitempty"`

	// Metadata for MatchMetadata: statement metadata key to the values
	// that match it, ANDed across keys and ORed within one. The rule
	// lowercases both sides and compares them for equality; there is no
	// wildcard, because metadata values are codec-chosen tokens. A key the
	// statement does not carry never matches. Plug-in codecs record their
	// wire verb under `<protocol>.verb`, so a rule reads
	// `{x-acmewire.verb: [PURGE]}`.
	Metadata map[string][]string `json:"metadata,omitempty" cap:"rule_metadata"`

	// HTTP-specific fields (Resources, Statuses, Fields, MaxDepth, ...).
	// Embedded so one ordered rule set can mix SQL and HTTP matchers; a
	// deployment fronting both a database and an API should not need two
	// evaluators with two orderings.
	httpRuleFields

	mcpRuleFields

	// compiled caches the Pattern regex; procedures the normalized
	// Procedures.
	compiled   *regexp.Regexp
	procedures [][]string
}

// Rules is an ordered set of local rules. The first match wins, so order
// expresses precedence.
type Rules struct {
	rules []Rule

	// scanner backs MatchPII rules. It is nil unless NewRulesWithScanner set
	// it, and NewRules rejects PII rules while it is nil.
	scanner Scanner

	// FailOpen inverts the error behavior: when a rule cannot be evaluated
	// (an invalid regex), allow instead of deny. Default false.
	FailOpen bool

	// DenyDeferred makes a deferring rule DENY instead of recording a
	// Finding. Default false.
	//
	// ActionDefer means: hand this match to a decision-maker. The only
	// evaluator that can rule on a Finding is a decide-phase OPA client,
	// which is the one place ec.Findings is read (see
	// OPAClient.findingsFor). A lane with no OPA therefore has no consumer
	// for the finding: the rule matches, the match is recorded, nobody
	// reads it, and the statement is allowed. An operator who wrote
	// `action: defer` on a rule protecting national identifiers asked for
	// the opposite of that.
	//
	// The sidecar sets this when the lane resolves to no OPA URL, which is
	// what lets one config file serve a deployment with OPA and a
	// deployment without it: the same rule defers where there is something
	// to defer TO, and denies where there is not.
	//
	// It changes ordering as well as outcome. A denial stops the rule set,
	// so with this set the FIRST deferring rule wins rather than the first
	// hard rule below it, and the same config run with and without OPA can
	// name a different rule in the audit record.
	DenyDeferred bool
}

// NewRules compiles a rule set. It returns an error listing every rule that
// failed to compile, so a bad config surfaces at startup rather than on the
// first request that happens to hit it.
func NewRules(rules []Rule) (*Rules, error) { return newRules(rules, false, true) }

// CompileRules builds a rule set as NewRulesWithScanner does, without
// refusing a resource pattern no request can reach (ValidRulePattern). A nil
// Scanner behaves as NewRules.
//
// It is for a rule set that must run as the release before that check: a
// document a control plane served, which the plane may have stored before
// it checked. Such a pattern matches what it matched then: nothing, or a
// request whose path holds that literal text. The caller warns about it.
func CompileRules(rules []Rule, s Scanner) (*Rules, error) {
	out, err := newRules(rules, s != nil, false)
	if err != nil {
		return nil, err
	}
	out.scanner = s
	return out, nil
}

// CheckCompile reports what CompileRules would refuse, without building.
func CheckCompile(rules []Rule, hasScanner bool) error {
	_, err := newRules(rules, hasScanner, false)
	return err
}

// ValidateRules reports what this build would refuse about a rule set, without
// building one.
//
// Exported for the control plane, which authors rules for sidecars it cannot
// run. The authority on what a sidecar accepts is the sidecar, so the control
// plane calls this rather than keeping a second list that passes its own test
// and still refuses the wrong thing the first time a rule type is added here.
// Same reason as daemon.CheckLimits and daemon.BaselineDoc.
//
// hasScanner says whether a detector will be attached, which is what decides
// a pii rule. A real sidecar links one; pass false to validate for a build
// that does not.
func ValidateRules(rules []Rule, hasScanner bool) error {
	_, err := newRules(rules, hasScanner, true)
	return err
}

// newRules is the shared constructor. hasScanner tells PII validation whether
// a Scanner will be attached, so a PII rule without one fails at startup
// instead of quietly allowing every statement. checkResources refuses a
// resource pattern no request can reach.
func newRules(rules []Rule, hasScanner, checkResources bool) (*Rules, error) {
	var problems []string
	out := make([]Rule, 0, len(rules))

	for i, r := range rules {
		if r.Name == "" {
			r.Name = fmt.Sprintf("rule[%d]", i)
		}
		switch r.Action {
		case "", ActionDefer:
		default:
			problems = append(problems, fmt.Sprintf(
				"%s: unknown action %q (empty denies, %q reports a finding)",
				r.Name, r.Action, ActionDefer))
		}
		if r.Action == ActionDefer && r.Type == MatchAIAnalysis {
			// The analyzer defers per risk level, and a rule saying both
			// would leave two answers for one question.
			problems = append(problems, r.Name+
				": ai_analysis defers per risk level through high/medium/low, not through action")
		}
		switch r.Type {
		case MatchDenyWords:
			if len(r.Words) == 0 {
				problems = append(problems, r.Name+": deny_words_list with no words")
			}
		case MatchPattern:
			if r.Pattern == "" {
				problems = append(problems, r.Name+": pattern_match with no pattern")
				break
			}
			re, err := regexp.Compile(r.Pattern)
			if err != nil {
				problems = append(problems, fmt.Sprintf("%s: bad pattern: %v", r.Name, err))
				break
			}
			r.compiled = re
		case MatchOperation:
			if len(r.Operations) == 0 {
				problems = append(problems, r.Name+": operation rule with no operations")
			}
		case MatchTable:
			if len(r.Tables) == 0 {
				problems = append(problems, r.Name+": table rule with no tables")
			}
			switch r.Access {
			case "", string(inspect.AccessRead), string(inspect.AccessWrite):
			default:
				problems = append(problems, fmt.Sprintf(
					"%s: unknown access %q (read, write, or empty for either)",
					r.Name, r.Access))
			}
		case MatchPII:
			if err := r.validatePII(hasScanner); err != nil {
				problems = append(problems, err.Error())
			}
		case MatchAIAnalysis:
			// Rules cannot evaluate this type: it needs a provider, a
			// deadline and a cache, none of which belong to a local
			// matcher. The sidecar lifts these rules out before
			// building a Rules, so one arriving here means it was
			// constructed by a caller that does not know to do that,
			// and silently accepting it would leave a guardrail that
			// loads, evaluates and matches nothing.
			problems = append(problems, r.Name+
				": ai_analysis rules are evaluated by the analyzer, not by the local rule set")
		case MatchHTTPResource, MatchHTTPStatus, MatchHTTPHeader:
			if err := r.validateHTTP(checkResources); err != nil {
				problems = append(problems, err.Error())
			}
		case MatchGRPCStatus:
			if err := r.validateGRPC(); err != nil {
				problems = append(problems, err.Error())
			}
		case MatchMetadata:
			if err := r.validateMetadata(); err != nil {
				problems = append(problems, err.Error())
			}
		case MatchProcedure:
			parts, err := r.compileProcedures()
			if err != nil {
				problems = append(problems, err.Error())
			}
			r.procedures = parts
		case MatchMCPTool, MatchMCPResource, MatchMCPPrompt:
			if err := r.validateMCP(); err != nil {
				problems = append(problems, err.Error())
			}
		default:
			// A new case here goes in RuleTypes too, or no control plane
			// ever serves it to this build.
			problems = append(problems, fmt.Sprintf("%s: unknown rule type %q", r.Name, r.Type))
		}
		out = append(out, r)
	}

	if len(problems) > 0 {
		return nil, fmt.Errorf("policy: invalid rules: %s", strings.Join(problems, "; "))
	}
	return &Rules{rules: out}, nil
}

// ActionDefer reports a match as a Finding instead of denying it.
//
// The string is shared with the analyzer's action vocabulary on purpose: an
// operator writing `action: defer` on a deny-words rule and `high: defer` on
// an ai_analysis rule is asking for the same thing, and two spellings of one
// idea is one too many.
const ActionDefer = "defer"

// Evaluate implements Evaluator. First match wins.
func (r *Rules) Evaluate(stmt inspect.Statement) Verdict {
	return r.EvaluateWith(stmt, &EvalContext{})
}

// EvaluateWith implements ContextualEvaluator.
//
// First match wins among rules that DENY. Deferring rules record and
// evaluation continues, so one statement can report several findings and
// still be denied by a hard rule further down.
func (r *Rules) EvaluateWith(stmt inspect.Statement, ec *EvalContext) Verdict {
	// Findings accumulate per rule TYPE rather than per rule, because a
	// policy asks "what did the PII scanner find", not "what did the rule
	// named no-cpf find". The rule names ride along inside.
	var deferred map[MatchType]Finding

	// Flushed on EVERY exit, including a denial. What the scanner found is
	// true whether or not a later rule refused the statement, and dropping
	// it on the deny path would make the record depend on rule ORDER: move
	// the hard rule above the deferring one and the finding disappears.
	defer func() {
		if ec == nil {
			return
		}
		for _, f := range deferred {
			ec.AddFinding(f)
		}
	}()

	// The procedures a client statement calls, read once: the lexer runs
	// over the text to find them, and a lane with several procedure rules
	// must not pay that per rule. Nil until the first procedure rule asks,
	// and never for a response, which calls nothing.
	var (
		called     []string
		calledRead bool
	)
	procedures := func() []string {
		if !calledRead {
			calledRead = true
			if stmt.Direction != inspect.FromServer {
				called = inspect.ProceduresOf(stmt)
			}
		}
		return called
	}

	var (
		decoded     *inspect.Statement
		decodeErr   error
		decodedRead bool
	)
	decodedStmt := func() (*inspect.Statement, error) {
		if !decodedRead {
			decodedRead = true
			text, changed, err := decodedText(stmt)
			decodeErr = err
			if changed {
				d := stmt
				d.Text = text
				decoded = &d
			}
		}
		return decoded, decodeErr
	}

	for _, rule := range r.rules {
		deferring := rule.Action == ActionDefer && !r.DenyDeferred
		if rule.Type == MatchProcedure {
			if !rule.inScope(stmt) || !rule.matchesProcedure(procedures()) {
				continue
			}
			if deferring {
				// The normalized name, not the client's spelling: a
				// policy compares against one form, and the raw name is
				// already in input.statement or input.metadata.
				deferred = recordMatch(deferred, rule, map[string]any{"procedure": rule.procedureValue(procedures())})
				continue
			}
			return DenyRule(rule, rule.messageOr(stmt))
		}
		// Rules owns the Scanner, so PII dispatches here rather than
		// inside Rule.matches.
		if rule.Type == MatchPII {
			hit, entities := rule.matchesPII(stmt, r.scanner)
			if !hit || deferring {
				d, err := decodedStmt()
				if err != nil {
					return decodeDenial(rule, err)
				}
				if d != nil {
					if h, more := rule.matchesPII(*d, r.scanner); h {
						hit, entities = true, appendUnique(entities, more...)
						slices.Sort(entities)
					}
				}
			}
			if !hit {
				continue
			}
			// Fall through to the denial below when nothing will
			// read the finding. Returning through the same path
			// keeps the deferred flush above running, so whatever
			// EARLIER deferring rules recorded still reaches the
			// context.
			if deferring {
				deferred = recordMatch(deferred, rule, map[string]any{
					"entities": entities,
				})
				continue
			}
			return DenyRule(rule, rule.piiMessage(entities))
		}

		matched, err := rule.matches(stmt)
		var alt *inspect.Statement
		if err == nil && (!matched || deferring) && rule.readsText() && rule.inScope(stmt) {
			d, derr := decodedStmt()
			if derr != nil {
				return decodeDenial(rule, derr)
			}
			if d != nil {
				var m bool
				if m, err = rule.matches(*d); m {
					matched, alt = true, d
				}
			}
		}
		if err != nil {
			if r.FailOpen {
				return Verdict{Err: err}
			}
			return Verdict{
				Denied:  true,
				Message: "policy evaluation failed; denying",
				Rule:    rule.Name,
				Source:  string(rule.Type),
				Err:     err,
			}
		}
		if !matched {
			continue
		}
		if deferring {
			deferred = recordMatch(deferred, rule, rule.findingValues(stmt))
			if alt != nil {
				deferred = recordMatch(deferred, rule, rule.findingValues(*alt))
			}
			continue
		}
		return DenyRule(rule, rule.messageOr(stmt))
	}
	return Allow()
}

// readsText reports whether the rule matches Statement.Text, so it also reads
// the text with its JSON escapes decoded.
func (r Rule) readsText() bool {
	return r.Type == MatchDenyWords || r.Type == MatchPattern
}

// decodeDenial denies also under FailOpen: the lane marked text as JSON that
// does not decode, which is a lane defect, not a rule outage.
func decodeDenial(rule Rule, err error) Verdict {
	return Verdict{
		Denied:  true,
		Message: "statement JSON could not be decoded; denying",
		Rule:    rule.Name,
		Source:  string(rule.Type),
		Err:     err,
	}
}

// recordMatch folds one matching rule into its type's finding.
//
// Values merge by union so two rules of one type report the whole of what
// they saw between them. Overwriting would mean a second pii rule matching
// one entity class hides the first rule's three.
func recordMatch(into map[MatchType]Finding, rule Rule, values map[string]any) map[MatchType]Finding {
	if into == nil {
		into = make(map[MatchType]Finding, 1)
	}
	f, seen := into[rule.Type]
	if !seen {
		f = Finding{
			Source: string(rule.Type),
			Rule:   rule.Name,
			Status: FindingOK,
			Values: map[string]any{},
		}
	}
	f.Values["rules"] = appendUnique(stringsIn(f.Values["rules"]), rule.Name)
	for k, v := range values {
		if list, ok := v.([]string); ok {
			f.Values[k] = appendUnique(stringsIn(f.Values[k]), list...)
			continue
		}
		f.Values[k] = v
	}
	into[rule.Type] = f
	return into
}

// findingValues is what a matched rule can tell a policy that the input
// document does not already carry.
//
// Most rule types answer "nothing": operation, table and the HTTP pair match
// on fields Rego can already read off input, so the finding's value is the
// match itself. deny_words is the exception worth naming, because which of
// several words fired is not recoverable from input.statement without
// reimplementing the matcher; procedure reports the normalized name for the
// same reason.
//
// A matched pattern's TEXT is never reported. It is content from the
// statement, and OPA's decision log is a copy of everything sent to it.
func (r Rule) findingValues(stmt inspect.Statement) map[string]any {
	switch r.Type {
	case MatchDenyWords:
		var hit []string
		upper := strings.ToUpper(stmt.Text)
		for _, w := range r.Words {
			if w != "" && strings.Contains(upper, strings.ToUpper(w)) {
				hit = append(hit, w)
			}
		}
		return map[string]any{"words": hit}
	}
	return nil
}

func stringsIn(v any) []string {
	out, _ := v.([]string)
	return out
}

func appendUnique(dst []string, add ...string) []string {
	for _, a := range add {
		if !slices.Contains(dst, a) {
			dst = append(dst, a)
		}
	}
	return dst
}

// messageOr is the operator's Message, or a generated one naming the rule
// and the operation. An `unknown` operation alone tells a user nothing they
// can act on, so the generated form carries the scanner's reason (`stored
// procedure; body is in the catalog`) or the codec's decode error: the
// statement was refused for what it is, not for what it does.
func (r Rule) messageOr(stmt inspect.Statement) string {
	if r.Message != "" {
		return r.Message
	}
	if stmt.Operation == inspect.OpUnknown {
		if why := stmt.Metadata[inspect.MetadataSQLIncomplete]; why != "" {
			return fmt.Sprintf("statement denied by policy rule %q (operation=unknown: %s)", r.Name, why)
		}
		if why := stmt.Metadata[inspect.MetadataParseError]; why != "" {
			return fmt.Sprintf("statement denied by policy rule %q (operation=unknown: parse error: %s)", r.Name, why)
		}
	}
	return fmt.Sprintf("statement denied by policy rule %q (operation=%s)", r.Name, stmt.Operation)
}

// inScope applies the Operations narrowing matches describes, for a rule
// type evaluated outside matches.
func (r Rule) inScope(stmt inspect.Statement) bool {
	if len(r.Operations) > 0 && r.Type != MatchOperation {
		return slices.ContainsFunc(r.Operations, func(op inspect.Operation) bool { return performs(stmt, op) })
	}
	return true
}

func (r Rule) matches(stmt inspect.Statement) (bool, error) {
	// Operations NARROWS every rule type except the one it defines.
	//
	// On a SQL lane this is rarely written: a pattern rule there reads one
	// kind of text. An SSH lane is the case that needs it, because one rule
	// set sees three kinds — a command line for exec_line, a variable name
	// for env_set, a path for every sftp_* — so a pattern written for one
	// of them would otherwise be evaluated against all three. ADR-0015's
	// worked rules are all scoped this way.
	//
	// It can only NARROW. A rule that does not set the field behaves
	// exactly as before, and a rule that does can match fewer statements
	// than it did, never more — which is why this is safe to apply to every
	// existing rule type rather than to a new one.
	//
	// MatchOperation is excluded because there the field IS the matcher;
	// narrowing it by itself would be a tautology.
	if !r.inScope(stmt) {
		return false, nil
	}

	// http.go handles the HTTP rule types, grpc.go the gRPC ones and
	// metadata.go the metadata type; ok=false means "not mine".
	if matched, ok := r.matchesHTTP(stmt); ok {
		return matched, nil
	}
	if matched, ok := r.matchesGRPC(stmt); ok {
		return matched, nil
	}
	if matched, ok := r.matchesMetadata(stmt); ok {
		return matched, nil
	}
	if matched, ok := r.matchesMCP(stmt); ok {
		return matched, nil
	}
	switch r.Type {
	case MatchDenyWords:
		upper := strings.ToUpper(stmt.Text)
		for _, w := range r.Words {
			if w == "" {
				continue
			}
			if strings.Contains(upper, strings.ToUpper(w)) {
				return true, nil
			}
		}
		return false, nil

	case MatchPattern:
		if r.compiled == nil {
			return false, fmt.Errorf("policy: rule %q has no compiled pattern", r.Name)
		}
		return r.compiled.MatchString(stmt.Text), nil

	case MatchOperation:
		return slices.ContainsFunc(r.Operations, func(op inspect.Operation) bool { return operationMatches(stmt, op) }), nil

	case MatchTable:
		if len(stmt.Relations) == 0 && len(stmt.Tables) == 0 {
			// An MCP statement without a tool is a catalog, a resource or a
			// prompt: there is no relation to determine.
			if stmt.Protocol == inspect.MCP && stmt.Metadata[inspect.MetadataMCPTool] == "" {
				return false, nil
			}
			// Could not determine the relations. Deny only when the rule
			// opted into that strictness.
			return r.RequireTableMatch, nil
		}
		for _, want := range r.Tables {
			want = strings.ToLower(want)
			// Relations carries the access; Tables does not. Prefer it
			// where the codec supplied it, so `access: write` means
			// something, and fall back for a caller-built Statement that
			// only set Tables.
			if len(stmt.Relations) > 0 {
				for _, got := range stmt.Relations {
					if !r.accessMatches(got.Access) {
						continue
					}
					if got.Name == want || strings.HasSuffix(got.Name, "."+want) {
						return true, nil
					}
				}
				continue
			}
			for _, got := range stmt.Tables {
				if got == want || strings.HasSuffix(got, "."+want) {
					return true, nil
				}
			}
		}
		return false, nil
	}
	return false, fmt.Errorf("policy: unknown rule type %q", r.Type)
}

// performs reports whether stmt performs op. An unknown statement still
// performs the effects the scanner saw: a PL/SQL block's DELETE is a delete,
// and its operation alone would let a rule naming delete miss it.
func performs(stmt inspect.Statement, op inspect.Operation) bool {
	return stmt.Operation == op || stmt.Operation == inspect.OpUnknown && slices.Contains(stmt.Effects, op)
}

// operationMatches reports whether an operation rule naming op matches stmt.
//
// `unknown` names a client statement the classifier could not read. A
// response is never one: it carries no verb, so the codecs report it as
// unknown (a Postgres result, every HTTP response on the relay), and an
// operation rule naming unknown would refuse every response on the lane
// (ENG-893, ENG-545). Only the operation rule: the operations scope of the
// other rule types still reaches responses through unknown, as it did.
func operationMatches(stmt inspect.Statement, op inspect.Operation) bool {
	if op == inspect.OpUnknown && stmt.Direction == inspect.FromServer {
		return false
	}
	return performs(stmt, op)
}

// accessMatches reports whether a relation's access satisfies the rule.
//
// An unset Access matches both, which is what every rule written before the
// split meant and the only reading that keeps them working.
func (r Rule) accessMatches(got inspect.Access) bool {
	switch r.Access {
	case "":
		return true
	case string(inspect.AccessWrite):
		return got == inspect.AccessWrite
	case string(inspect.AccessRead):
		return got == inspect.AccessRead
	}
	return true
}

// --- chaining ------------------------------------------------------------

// Chain evaluates every evaluator in order and returns the first denial.
//
// The intended order is local rules first, OPA second: a statement that a
// local rule already forbids never costs a network round-trip, and OPA stays
// off the hot path for the obvious cases.
//
// # Only a denial stops the chain
//
// An evaluator reports a broken evaluation through Err and decides for
// itself whether that means deny; a fail-open evaluator returns
// Denied=false with Err set. Treating a non-nil Err as a stop condition
// would let a fail-open evaluator suppress every evaluator behind it, so one
// unreachable OPA or one uncompilable regex would silently disable the rest
// of the policy, the opposite of what an operator asked for by choosing
// fail-open for availability.
//
// So Err accumulates and evaluation continues. The errors travel on the
// returned Verdict either way, including on a denial, because the caller
// audits them and a degraded evaluator is worth recording even when a later
// one denied anyway.
type Chain []Evaluator

// Annotation keys with defined merge semantics.
//
// Only keys whose merge Chain has to know about live here. A producer's own
// vocabulary belongs in the producer's package: the analyzer's ai_status is
// merged by the analyzer before it is written, so Chain never has to rank it
// and this package never has to name it.
//
// These two survive the rule because store/ reads risk_level to roll a
// session's highest risk up onto its record, so the key and its
// highest-wins fold are load-bearing outside the producer.
const (
	// AnnotationRiskLevel is one of low, medium or high.
	AnnotationRiskLevel = "risk_level"

	// AnnotationRiskAction is what that level mapped to. It is meaningful
	// only beside the level it came from, which is why it merges as part
	// of a unit with the level.
	AnnotationRiskAction = "risk_action"
)

// riskRank orders risk levels for a highest-wins merge. An unrecognized
// level ranks zero so it never displaces a real one.
func riskRank(level string) int {
	switch level {
	case "high":
		return 3
	case "medium":
		return 2
	case "low":
		return 1
	}
	return 0
}

// mergeAnnotations folds src into dst and returns the result.
//
// Every key is last-write-wins except risk, which is highest-wins and travels
// with its action as a PAIR. A lane may carry several producers emitting the
// same two keys, so last-write-wins would let one that rated a statement low
// erase one that rated it high. The audit record carries a single risk_level
// and the session rollup keeps the highest across statements, so a downgrade
// here silently understates the session.
//
// The pair moves together because an action is only meaningful beside the
// level that produced it. Merging the two independently can yield {high,
// allow} out of a high→warn rule and a low→allow one, describing a mapping
// no rule configured.
//
// A producer wanting anything other than last-write-wins for its OWN keys
// folds them before writing: it can read the accumulated set off the
// EvalContext, which is cheaper than teaching this function every vocabulary
// in the process.
func mergeAnnotations(dst, src map[string]string) map[string]string {
	if len(src) == 0 {
		return dst
	}
	if dst == nil {
		dst = make(map[string]string, len(src))
	}

	for k, v := range src {
		switch k {
		case AnnotationRiskLevel, AnnotationRiskAction:
			// Handled below, as a pair.
		default:
			dst[k] = v
		}
	}

	incoming, hasLevel := src[AnnotationRiskLevel]
	if !hasLevel {
		// An action with no level of its own: a producer that denied
		// without ever classifying. A denial short-circuits the chain,
		// so this is the last word on what happened to the statement
		// and it keeps any level an earlier rule established.
		if action, ok := src[AnnotationRiskAction]; ok {
			dst[AnnotationRiskAction] = action
		}
		return dst
	}
	if riskRank(incoming) <= riskRank(dst[AnnotationRiskLevel]) {
		// Strictly lower, or a tie the incumbent already answered.
		return dst
	}
	dst[AnnotationRiskLevel] = incoming
	if action, ok := src[AnnotationRiskAction]; ok {
		dst[AnnotationRiskAction] = action
	} else {
		// A level with no action would otherwise sit beside the
		// previous rule's action and misreport what was done.
		delete(dst, AnnotationRiskAction)
	}
	return dst
}

// Evaluate implements Evaluator.
func (c Chain) Evaluate(stmt inspect.Statement) Verdict {
	return c.EvaluateWith(stmt, &EvalContext{})
}

// EvaluateWith implements ContextualEvaluator, so a caller can seed the
// per-connection facts and so chains nest.
//
// Evaluators inside see what the ones before them established, which is how a
// producer's finding reaches a policy and how a policy reaches back to
// request a producer that would not otherwise have run.
//
// The outermost chain runs a requested review after its last evaluator
// allowed, so a decision placed after the producer that asked for it denies
// before anything is filed or spent (ADR-0030).
func (c Chain) EvaluateWith(stmt inspect.Statement, ec *EvalContext) Verdict {
	ec.depth++
	defer func() { ec.depth-- }()

	var errs error
	for _, e := range c {
		v := c.runElement(e, stmt, ec)
		// Annotations survive an allow, which is the point of them: the
		// analyzer's risk level belongs in the audit record whether or
		// not anything denied.
		ec.Annotations = mergeAnnotations(ec.Annotations, v.Annotations)
		if v.Denied {
			v.Err = errors.Join(errs, v.Err)
			v.Annotations = ec.Annotations
			return v
		}
		errs = errors.Join(errs, v.Err)
	}
	if r := ec.review; r != nil && ec.depth == 1 {
		requests := ec.requests
		ec.review, ec.requests = nil, 0
		if requests > 1 {
			v := Deny("review", "more than one evaluator asked for human approval "+
				"of this statement; denying")
			v.Source = SourceReview
			v.Err = errs
			v.Annotations = ec.Annotations
			return v
		}
		v := c.resolveReview(r, ec)
		ec.Annotations = mergeAnnotations(ec.Annotations, v.Annotations)
		v.Err = errors.Join(errs, v.Err)
		v.Annotations = ec.Annotations
		return v
	}
	return Verdict{Err: errs, Annotations: ec.Annotations}
}

// Staged is implemented by an evaluator that knows which telemetry stage
// it is: the local rules and the OPA client are policy with an engine, the
// analyzer is its own stage. Chain times an element only when it says.
// Declared as an optional interface rather than a method on Evaluator so a
// test fake or a third-party evaluator stays one method.
type Staged interface {
	TelemetryStage() (stage telemetry.Stage, engine string)
}

// TelemetryStage implements Staged.
func (r *Rules) TelemetryStage() (telemetry.Stage, string) {
	return telemetry.StagePolicy, telemetry.EngineRules
}

// TelemetryStage implements Staged.
func (c *OPAClient) TelemetryStage() (telemetry.Stage, string) {
	return telemetry.StagePolicy, telemetry.EngineOPA
}

// runElement evaluates one element, timed as its stage when the context
// records telemetry and the element names one.
//
// The stage's context replaces ConnCtx for the duration, so an evaluator
// that makes an HTTP call under ConnCtx (OPA, a model provider) carries the
// stage's span to it. ConnCtx is restored after: a later element must not
// nest under an earlier one's span.
func (c Chain) runElement(e Evaluator, stmt inspect.Statement, ec *EvalContext) Verdict {
	var end telemetry.EndStage
	if ec.Telemetry != nil {
		if s, ok := e.(Staged); ok {
			stage, engine := s.TelemetryStage()
			var stageCtx context.Context
			stageCtx, end = ec.Telemetry.BeginStage(ctxOrBackground(ec.ConnCtx), stage, engine)
			saved := ec.ConnCtx
			ec.ConnCtx = stageCtx
			defer func() { ec.ConnCtx = saved }()
		}
	}
	var v Verdict
	if ce, ok := e.(ContextualEvaluator); ok {
		v = ce.EvaluateWith(stmt, ec)
	} else {
		v = e.Evaluate(stmt)
	}
	if end != nil {
		outcome := telemetry.OutcomeAllow
		if v.Denied {
			outcome = telemetry.OutcomeDeny
		}
		end(outcome, v.Err)
	}
	return v
}

// resolveReview runs the hold, timed as the review stage.
//
// The outcome is the review's own vocabulary rather than allow/deny: a
// denial because the client left mid-hold and one because an approver
// rejected are the same verdict to the gate and different facts to the
// operator reading the histogram.
//
// The stage's context is not handed to the hold: Resolve takes none, and
// the producer captured its own (the analyzer's, with the hold detail on
// it) when it asked. The review span therefore has the duration and the
// outcome and no children; the hold's control-plane calls carry the
// analyzer stage's trace context, which is where the hold was requested.
func (c Chain) resolveReview(r *ReviewRequest, ec *EvalContext) Verdict {
	if ec.Telemetry == nil {
		return r.Resolve()
	}
	_, end := ec.Telemetry.BeginStage(ctxOrBackground(ec.ConnCtx), telemetry.StageReview, "")
	v := r.Resolve()
	end(reviewOutcome(v, ec.ConnCtx), v.Err)
	return v
}

// reviewOutcome names how a hold ended, for telemetry. The set is closed:
// a status this build does not know, or a denial with no status (the
// plane unreachable, a second review request), is ReviewDenied, so the
// label never grows a value no dashboard was written for.
func reviewOutcome(v Verdict, connCtx context.Context) string {
	if !v.Denied {
		return telemetry.ReviewApproved
	}
	if connCtx != nil && connCtx.Err() != nil {
		return telemetry.ReviewDisconnected
	}
	status := ""
	if v.Review != nil {
		status = strings.ToLower(v.Review.Status)
	}
	switch status {
	case "rejected":
		return telemetry.ReviewRejected
	case "expired":
		return telemetry.ReviewExpired
	case "revoked":
		return telemetry.ReviewRevoked
	}
	return telemetry.ReviewDenied
}

func ctxOrBackground(ctx context.Context) context.Context {
	if ctx == nil {
		return context.Background()
	}
	return ctx
}

// --- observe mode --------------------------------------------------------

// AnnotationWouldDeny names the rule that would have refused a statement an
// Observe wrapper let through.
//
// It is the entire output of a dry run. An operator counts a week of these
// out of the audit trail and reads what enforcement is about to cost before
// switching a lane to it.
const AnnotationWouldDeny = "guardrails.would_deny"

// Observe turns a denial from the wrapped Evaluator into an allow that still
// names the rule that objected.
//
// It is what observe mode builds instead of skipping evaluation. The old
// off-switch configured no evaluator at all, so the gate allowed on its first
// line and wrote an audit record with an empty rule and an empty message: a
// week of running that way told an operator nothing about what would have
// been refused, which is the one question the mode exists to answer. Here the
// chain runs in full and records the answer, and a dry run therefore costs
// what enforcement costs.
//
// Only the DECISION is reversed. Message, Rule and Err travel through
// untouched, because audit.StatementEvent takes allowed, rule and message as
// independent arguments and the gate already passes all three off the
// verdict. An allowed verdict that names a rule is a complete dry-run record
// with no change anywhere downstream.
//
// Observe switches off nothing else: a stream the codec cannot parse safely
// still denies, and a failed audit write still denies on a fail-closed sink.
// Neither is a guardrail verdict, so neither passes through here.
type Observe struct{ Evaluator Evaluator }

// Evaluate implements Evaluator.
func (o Observe) Evaluate(stmt inspect.Statement) Verdict {
	if o.Evaluator == nil {
		return Allow()
	}
	return o.observe(o.Evaluator.Evaluate(stmt))
}

// EvaluateWith implements ContextualEvaluator, delegating to the inner
// evaluator's own EvaluateWith wherever it has one.
//
// Implementing BOTH methods is load-bearing rather than tidy. Gate.evaluate
// type-asserts its configured evaluator for ContextualEvaluator and only then
// seeds the session facts onto the context, and Chain does the same for every
// evaluator it holds. A wrapper carrying only Evaluate fails that assertion,
// so wrapping a chain in observe mode would silently empty input.context on
// every OPA call and drop every Finding a deferring rule recorded. The lane
// would keep denying nothing, correctly, while its Rego quietly stopped
// seeing who asked.
//
// A nil inner evaluator allows. A lane whose chain resolved to nothing gets a
// nil Evaluator, and observe is the mode most likely to be set on a lane that
// has not been given rules yet.
func (o Observe) EvaluateWith(stmt inspect.Statement, ec *EvalContext) Verdict {
	if o.Evaluator == nil {
		return Allow()
	}
	if ce, ok := o.Evaluator.(ContextualEvaluator); ok {
		return o.observe(ce.EvaluateWith(stmt, ec))
	}
	return o.observe(o.Evaluator.Evaluate(stmt))
}

// observe flips a denial and records the rule behind it.
func (o Observe) observe(v Verdict) Verdict {
	if !v.Denied {
		return v
	}
	v.Denied = false

	// A fresh map on every denial. The inner evaluator hands back a map it
	// may still own: Chain returns the EvalContext's own annotation map,
	// and that map outlives the verdict. Writing the rule name into it
	// would leak one statement's would_deny onto the audit record of every
	// statement that followed it through the same context.
	ann := make(map[string]string, len(v.Annotations)+1)
	for k, val := range v.Annotations {
		ann[k] = val
	}
	ann[AnnotationWouldDeny] = v.Rule
	v.Annotations = ann
	return v
}
