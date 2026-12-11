// Package analyzer classifies statements with a language model and turns the
// classification into an allow, warn or block.
//
// It is the third evaluator in the policy chain, after the local rules and
// OPA, and it is the only one that costs money and hundreds of milliseconds
// per call. Everything in this package exists to make that cost visible and
// bounded: a trigger narrows what is worth asking about, a cache collapses
// repeated statement shapes onto one verdict, and a per-session budget stops
// a runaway client from becoming a runaway invoice.
//
// The package holds no provider. A Provider is registered by an
// implementation package (analyzer/anthropic, analyzer/openai,
// analyzer/gemini, analyzer/vertex) and resolved by name, which keeps a
// provider that needs a dependency out of the root.
package analyzer

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"

	"github.com/hoophq/hoop/sidecar/audit"
	"github.com/hoophq/hoop/sidecar/inspect"
	"github.com/hoophq/hoop/sidecar/policy"
)

// RiskLevel is the model's classification of one statement.
//
// Three levels, not a score. The classification comes from which tool the
// model chose to call, so there is no confidence number underneath to expose,
// and inventing one would imply a precision the method does not have.
type RiskLevel string

const (
	RiskLow    RiskLevel = "low"
	RiskMedium RiskLevel = "medium"
	RiskHigh   RiskLevel = "high"
)

// Valid reports whether r is one of the three levels.
func (r RiskLevel) Valid() bool {
	switch r {
	case RiskLow, RiskMedium, RiskHigh:
		return true
	}
	return false
}

// Metadata keys the analyzer writes onto a verdict's annotations, which the
// gate copies onto the audit event.
//
// The vocabulary is fixed and short on purpose. audit.SinkOptions redaction
// fingerprints Statement and the content fields of HTTP (Body, Target, Query
// values) but leaves Event.Metadata alone, so anything written here lands
// in the trail verbatim regardless of the operator's redact_statements
// setting. Only classifications go here, never a value the statement carried.
// Model prose goes only through Config.RecordRedact.
const (
	// MetadataAITitle and MetadataAIExplanation are the model's title and
	// reasoning, after Config.RecordRedact, on the evaluation whose risk
	// level the trail keeps. A sink that redacts statements drops the
	// reasoning.
	MetadataAITitle       = audit.MetadataAITitle
	MetadataAIExplanation = audit.MetadataAIExplanation

	// The resource check behind that evaluation: the block the model read
	// (after Config.RecordRedact), a CheckStatus, the milliseconds a check
	// query took, and why it did not run or was partial.
	MetadataResourceCheck       = "resource_check"
	MetadataResourceCheckStatus = "resource_check_status"
	MetadataResourceCheckMS     = "resource_check_ms"
	MetadataResourceCheckReason = "resource_check_reason"

	// MetadataRiskLevel is read by store.MemoryStore and the SQLite store
	// to roll a session's highest risk up onto its record. The key name is
	// theirs, not ours: changing it silently disables the rollup.
	//
	// Defined in policy because policy.Chain has to merge these keys and
	// cannot import this package. One definition, two readers.
	MetadataRiskLevel = policy.AnnotationRiskLevel

	// MetadataAction records what the risk mapped to, so a reviewer can
	// tell a high-risk statement that was allowed under a warn policy from
	// one that was blocked. It merges as a PAIR with MetadataRiskLevel; see
	// policy.mergeAnnotations.
	MetadataAction = policy.AnnotationRiskAction

	// MetadataAIRule names the rule that produced the level, so a lane
	// carrying two ai_analysis rules can be told apart in the trail.
	MetadataAIRule = "ai_rule"

	// MetadataReviewID names the review a held statement is waiting on, or
	// the one that released it.
	//
	// An id, never content, so it belongs in Metadata under the same rule
	// as the classifications: it is the handle a developer quotes to an
	// approver, and it is what ties this audit record to a decision a
	// human made somewhere else entirely.
	MetadataReviewID = "review_id"

	// MetadataReviewMode records how a held statement waited, and
	// MetadataReviewModeSource who chose that. An agent's statement denied at
	// once and a human's held for minutes read the same without them.
	MetadataReviewMode       = "review_mode"
	MetadataReviewModeSource = "review_mode_source"

	// MetadataReviewMatchIgnored counts the body values match_ignore left
	// out of the filed bytes. The statement that ran can differ from the
	// one the reviewer read in exactly those values.
	MetadataReviewMatchIgnored = "review_match_ignored"

	// MetadataAIStatus records what the analyzer did. It is the key that
	// separates "rated low" from "never asked", "provider down" and
	// "budget spent". All four look like an absent risk_level to anything
	// reading the trail.
	//
	// Defined here rather than in policy because nothing outside this
	// package needs to understand it: the analyzer folds its own findings,
	// so policy.Chain never has to rank a status it cannot interpret.
	MetadataAIStatus = "ai_status"

	// MetadataHandoffDecision is the action the hand-off agent selected on
	// an ai-handoff level: allow, warn, block or require_approval.
	// MetadataAction stays ai-handoff.
	MetadataHandoffDecision = "handoff_decision"

	// MetadataHandoffReason is the hand-off agent's reason, or the fixed
	// reason of a fail-safe decision. The agent's reason is model prose
	// under the same exception as MetadataApprovalReason: kept only after
	// Config.RecordRedact ran on it, bounded by maxAgentReasonBytes.
	MetadataHandoffReason = "handoff_reason"
)

// Source is the key this producer's findings appear under in a policy's
// input document, as `input.findings.ai_analysis`.
//
// It matches the rule type an operator writes in YAML, so the thing they
// configured and the thing their Rego addresses have one name.
const Source = string(policy.MatchAIAnalysis)

// Statuses this producer reports. They refine policy's generic set rather
// than replacing it: Budget, RateLimited and Refused are all
// policy.FindingUnavailable with a reason, and the trail keeps the specific
// word because an operator tuning max_calls, one tuning rate_limit and one
// tuning send: refuse are chasing different things. ModelRefused is
// policy.FindingOK with a reason.
const (
	StatusOK      = policy.FindingOK
	StatusCached  = policy.FindingCached
	StatusSkipped = policy.FindingSkipped
	StatusError   = policy.FindingError

	// StatusBudget means the process-wide call budget was spent.
	StatusBudget = "budget_exhausted"

	// StatusRateLimited means the rate limit's bucket was empty. Unlike a
	// spent budget it clears by itself as the bucket refills.
	StatusRateLimited = "rate_limited"

	// StatusRefused means the content carried a detected entity and
	// send=refuse forbade transmitting it.
	StatusRefused = "refused"

	// StatusModelRefused means the model declined to classify. The finding is
	// ok at Config.RefusalLevel, or StatusError without one; both name it.
	StatusModelRefused = "model_refused"
)

// findingStatus maps a reported status onto policy's generic vocabulary, so a
// Rego author can write `status == "unavailable"` without learning this
// package's reasons, and read `reason` when they care which.
func findingStatus(status string) string {
	switch status {
	case StatusBudget, StatusRateLimited, StatusRefused:
		return policy.FindingUnavailable
	case StatusModelRefused:
		return policy.FindingOK
	}
	return status
}

// statusReason names a generic status's specific cause, or nothing when the
// status already says everything.
func statusReason(status string) string {
	switch status {
	case StatusBudget, StatusRateLimited, StatusRefused, StatusModelRefused:
		return status
	}
	return ""
}

// rank orders risk for "keep the highest seen" rollups. An unknown level
// ranks zero so it never displaces a real one.
func (r RiskLevel) rank() int {
	switch r {
	case RiskHigh:
		return 3
	case RiskMedium:
		return 2
	case RiskLow:
		return 1
	}
	return 0
}

// Action is what the operator wants done at a given risk level.
type Action string

const (
	// ActionAllow forwards the statement. The verdict is still audited.
	ActionAllow Action = "allow"

	// ActionWarn forwards the statement and records the risk. It is the
	// observe-only setting for one tier of one rule, which is how an
	// operator rolls out a block on high while watching medium.
	ActionWarn Action = "warn"

	// ActionBlock refuses the statement.
	ActionBlock Action = "block"

	// ActionDefer forwards the statement and hands the decision to a later
	// evaluator, which in practice means a decide-phase OPA reading
	// input.findings.ai_analysis.values.risk_level.
	//
	// It moves "high risk means block" out of a line of YAML and into the
	// Rego their InfoSec team already owns. The analyzer still classifies,
	// still annotates and still audits; it stops being the thing that
	// decides.
	//
	// A deferred level with nothing behind it to decide would allow
	// everything, so the sidecar refuses the combination at startup rather
	// than shipping a guardrail that quietly does nothing.
	ActionDefer Action = "defer"

	// ActionRequireReview holds the statement for human approval.
	//
	// A review is filed with the backend Config.Review reaches, and the
	// statement waits on its connection for a few minutes while the review
	// is pending. An approval in that window releases it there. After it,
	// the statement is refused with the review id in the message, and the
	// release happens on a RETRY, which the backend matches against the
	// exact bytes it already approved.
	//
	// That is why an approval is spent once and why the statement sent for
	// review is the raw text rather than the model's input: both sides
	// have to be comparing the same bytes.
	ActionRequireReview Action = "require_review"

	// ActionRequireApproval is ActionRequireReview spelled the way the
	// product names the concept. It is an alias an operator may write, and
	// Canonical turns it into ActionRequireReview: the control plane serves
	// require_review, every released sidecar decodes it, and the audit
	// record keeps one value for one behaviour.
	ActionRequireApproval Action = "require_approval"

	// ActionHandoff asks a second model turn, the hand-off agent, to
	// select the action from the level's allowed actions (Config.Handoffs).
	// The agent can never select ActionHandoff.
	ActionHandoff Action = "ai-handoff"
)

// Valid reports whether a is a known action.
func (a Action) Valid() bool {
	switch a {
	case ActionAllow, ActionWarn, ActionBlock, ActionDefer, ActionRequireReview, ActionRequireApproval,
		ActionHandoff:
		return true
	}
	return false
}

// Canonical folds an alias onto the action it spells, so a comparison
// against ActionRequireReview holds for both spellings. Any other value,
// unknown ones included, comes back as is.
func (a Action) Canonical() Action {
	if a == ActionRequireApproval {
		return ActionRequireReview
	}
	return a
}

// Result is one classification, before any action is applied.
type Result struct {
	// RiskLevel is the model's verdict.
	RiskLevel RiskLevel

	// Title is a short operator-readable summary. It reaches the end user
	// in the protocol's error frame when the action is block, so it must
	// never quote a value the statement contained.
	Title string

	// Explanation is the model's reasoning, longer than Title. A block
	// sends it to the client after Title when the lane sets no message. The
	// trail keeps it redacted, never in the deny message.
	Explanation string

	// Title and Explanation as the trail keeps them, set once per call so a
	// cached verdict is not redacted again.
	recordTitle, recordExplanation string

	// judged is the content the model read. The cache shares a verdict
	// across values, so only that content gets Explanation.
	judged [sha256.Size]byte

	// refusal is set when a model refusal stands in for the verdict.
	refusal *RefusalError
}

// Provider performs one classification.
//
// Implementations are registered with Register and selected by name from the
// config. A Provider MUST be safe for concurrent use: one instance serves
// every lane and every connection in the process.
type Provider interface {
	// Name reports the config name this provider answers to.
	Name() string

	// Classify sends content to the model under systemPrompt and returns
	// its verdict.
	//
	// systemPrompt is already assembled by BuildSystemPrompt, so a provider
	// passes it through verbatim and never appends to it. The prompt is a
	// per-CALL argument rather than provider state because two rules on one
	// lane can carry different guidance while sharing one provider, one
	// credential and one token source.
	//
	// It MUST respect ctx: the caller sets a deadline, and a provider that
	// ignores it stalls a proxied connection for as long as the upstream
	// cares to take.
	Classify(ctx context.Context, systemPrompt, content string) (*Result, error)
}

// Content is what gets sent to the model for one statement.
//
// It is built by a Builder rather than assembled inline so that adding a
// codec does not mean editing this package. The registry's promise is that a
// new protocol costs one package and nothing else; a switch on protocol here
// would quietly break it.
type Content struct {
	// Text is the prompt body.
	Text string

	// CacheKey identifies the statement SHAPE, not its bytes. Two
	// statements differing only in a literal MUST produce the same key:
	// the risk is in the shape, and re-classifying `WHERE id = 2` after
	// `WHERE id = 1` buys nothing and costs a round trip.
	CacheKey string
}

// Builder renders a statement into model input for one protocol.
type Builder interface {
	// Protocol reports which protocol this builder renders.
	Protocol() inspect.Protocol

	// Build returns the content for a statement, or ok=false when the
	// statement carries nothing worth classifying (an HTTP request with no
	// body, a codec message that is not a statement at all).
	Build(stmt inspect.Statement, maxBytes int) (Content, bool)
}

// ErrUnknownProvider is returned by NewProvider for an unregistered name.
var ErrUnknownProvider = errors.New("sidecar/analyzer: unknown provider")

// Truncate cuts s to at most maxBytes on a rune boundary, appending a marker
// when it cut. A provider's input is bounded so one oversized body cannot
// dominate a bill, and the marker tells the model its input is partial rather
// than letting it reason about a sentence that stops mid-word.
//
// Exported because every Builder needs it and each reimplementing it would
// drift on the boundary rule.
func Truncate(s string, maxBytes int) string {
	if maxBytes <= 0 || len(s) <= maxBytes {
		return s
	}
	const marker = "\n...[truncated]"
	cut := maxBytes
	if cut > len(s) {
		cut = len(s)
	}
	// Back off to a rune boundary so a multi-byte character is not split
	// into replacement bytes.
	for cut > 0 && !utf8Start(s[cut]) {
		cut--
	}
	return s[:cut] + marker
}

// utf8Start reports whether b can begin a UTF-8 rune (i.e. is not a
// continuation byte).
func utf8Start(b byte) bool { return b&0xC0 != 0x80 }

// normalizeSpace collapses runs of whitespace to a single space and trims the
// ends. Two statements differing only in formatting are the same shape, so
// they must hash to the same cache key.
func normalizeSpace(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

// describeProviders lists registered provider names for an error message.
func describeProviders(names []string) string {
	if len(names) == 0 {
		return "none are linked into this binary"
	}
	return fmt.Sprintf("linked: %s", strings.Join(names, ", "))
}

// RefuseSentinel is what a Redact function returns for content that must not
// be transmitted at all.
//
// It is a sentinel rather than an error because Redact sits on the data path
// and returns a string; the Evaluator recognizes it and denies locally
// without a network call. The value is unprintable so no real statement can
// collide with it.
const RefuseSentinel = "\x00sidecar:refuse\x00"

// fingerprint returns a short stable hash of s, used to fold the system
// prompt into a cache key so a reworded prompt does not keep serving verdicts
// the previous one produced.
func fingerprint(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:6])
}
