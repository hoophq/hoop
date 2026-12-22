package analyzer

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/hoophq/hoop/sidecar/inspect"
	"github.com/hoophq/hoop/sidecar/policy"
	"github.com/hoophq/hoop/sidecar/telemetry"
)

// DefaultTimeout bounds one classification. It is deliberately short: the
// call sits inline on a proxied connection, and a model that has not answered
// in ten seconds has already cost more than its verdict is worth.
const DefaultTimeout = 10 * time.Second

// DefaultReviewTimeout is the least time one approval filing gets. The
// control plane can run AI routing (up to 20 s) before it answers a filing
// that opens a new review (ENG-663).
const DefaultReviewTimeout = 30 * time.Second

// DefaultMaxInputBytes bounds what is sent per statement.
const DefaultMaxInputBytes = 8 << 10

// Trigger decides whether a statement is worth classifying.
//
// It is the first and cheapest cost control. A zero Trigger matches
// NOTHING; All matches everything. The split exists because the two
// callers mean different things by an absent trigger: the sidecar sets All
// for an ungated lane that omitted its trigger (the operator asked for
// everything, out loud, and max_calls and the cache bound the bill), while
// a gated lane keeps the zero trigger so the gate-phase policy stays the
// only thing that spends money — Rego's silence must keep meaning "skip",
// or a policy that answers nothing would start paying for every statement.
type Trigger struct {
	// All classifies every statement, overriding the lists below. Exclude
	// still narrows it.
	All bool

	// Operations matches the statement's normalized verb.
	Operations []inspect.Operation

	// Tables matches any referenced table, lowercased.
	//
	// Tables is best effort in the codec, so a statement whose tables could
	// not be determined does NOT match a table trigger. Trigger on
	// operations for anything load-bearing.
	Tables []string

	// Resources matches an HTTP resource with a glob, using the same
	// matcher as an http_resource policy rule.
	Resources []string

	// Any matches a statement that meets every field of one item. Items
	// OR with each other and with the three lists above.
	Any []TriggerItem

	// Exclude drops a statement that meets every field of one item,
	// whatever matched it. It narrows All too.
	Exclude []TriggerItem
}

// TriggerItem is one condition of Trigger.Any or Trigger.Exclude: every field
// it names must match. New refuses an item that names none, because it would
// match every statement by checking nothing.
type TriggerItem struct {
	Operations []inspect.Operation
	Tables     []string
	Resources  []string
}

func (i TriggerItem) isZero() bool {
	return len(i.Operations) == 0 && len(i.Tables) == 0 && len(i.Resources) == 0
}

// matches reports whether stmt meets every field of the item; op is
// selectOperation on an Any item and matchOperation on an Exclude item.
func (i TriggerItem) matches(stmt inspect.Statement, op func([]inspect.Operation, inspect.Statement) bool) bool {
	return (len(i.Operations) == 0 || op(i.Operations, stmt)) &&
		(len(i.Tables) == 0 || matchTable(i.Tables, stmt)) &&
		(len(i.Resources) == 0 || matchResource(i.Resources, stmt))
}

// IsZero reports whether the trigger selects nothing. Exclude alone selects
// nothing, so a trigger carrying only Exclude is zero.
func (t Trigger) IsZero() bool {
	return !t.All && len(t.Operations) == 0 && len(t.Tables) == 0 &&
		len(t.Resources) == 0 && len(t.Any) == 0
}

// validate refuses an item that names no field.
func (t Trigger) validate() error {
	for _, list := range [...]struct {
		name  string
		items []TriggerItem
	}{{"any", t.Any}, {"exclude", t.Exclude}} {
		for i, item := range list.items {
			if item.isZero() {
				return fmt.Errorf("sidecar/analyzer: trigger %s[%d] names no "+
					"operations, tables or resources", list.name, i)
			}
		}
	}
	return nil
}

// matches reports whether stmt should be classified.
func (t Trigger) matches(stmt inspect.Statement) bool {
	for _, item := range t.Exclude {
		if item.matches(stmt, matchOperation) {
			return false
		}
	}
	if t.All || selectOperation(t.Operations, stmt) || matchTable(t.Tables, stmt) ||
		matchResource(t.Resources, stmt) {
		return true
	}
	for _, item := range t.Any {
		if item.matches(stmt, selectOperation) {
			return true
		}
	}
	return false
}

// matchOperation matches the statement's own operation.
func matchOperation(ops []inspect.Operation, stmt inspect.Statement) bool {
	return slices.Contains(ops, stmt.Operation)
}

// selectOperation is matchOperation for selecting. SQL an http lane read out
// of a request body also matches the method of the request that carried it
// (the key is a literal: analyzer does not import codec/http). That request
// is not sent to the model, so without this a trigger naming its method
// would classify nothing on the route. An Exclude item reads the SQL's own
// operation only: excluding post skips the requests, as it did, and not the
// SQL they carry.
func selectOperation(ops []inspect.Operation, stmt inspect.Statement) bool {
	if matchOperation(ops, stmt) {
		return true
	}
	if m := stmt.Metadata["http.sql_method"]; m != "" && slices.Contains(ops, inspect.Operation(m)) {
		return true
	}
	return mcpSQLTool(stmt) != "" && slices.Contains(ops, inspect.OpCall)
}

// matchTable also matches SQL an mcp lane read out of a tool call by the
// tool's name, which the call itself carries in Tables.
func matchTable(tables []string, stmt inspect.Statement) bool {
	tool := mcpSQLTool(stmt)
	for _, want := range tables {
		if tool != "" && strings.EqualFold(want, tool) {
			return true
		}
		for _, got := range stmt.Tables {
			if strings.EqualFold(want, got) {
				return true
			}
		}
	}
	return false
}

// mcpSQLTool names the tool whose call carried stmt, when stmt is SQL an mcp
// lane read out of its arguments.
func mcpSQLTool(stmt inspect.Statement) string {
	if _, ok := stmt.Metadata[inspect.MetadataMCPSQLIndex]; !ok {
		return ""
	}
	return stmt.Metadata[inspect.MetadataMCPTool]
}

// matchResource matches an HTTP target: an HTTP statement's resource, or
// the route of the request that carried SQL an http lane read out of its
// body. Any other statement never matches, so an item pairing resources
// with operations stays on the http lane.
func matchResource(patterns []string, stmt inspect.Statement) bool {
	var target string
	switch {
	case stmt.HTTP != nil:
		target = stmt.HTTP.Resource
		if target == "" {
			target = stmt.HTTP.Path
		}
	default:
		// SQL an http lane read out of a request body has no HTTP detail;
		// it names the route of the request that carried it (the key is a
		// literal: analyzer does not import codec/http). That request is not
		// sent to the model, so without this a resource trigger on the route
		// would classify nothing there.
		target = stmt.Metadata["http.sql_resource"]
	}
	if target == "" {
		return false
	}
	for _, pattern := range patterns {
		if policy.MatchResource(pattern, target) {
			return true
		}
	}
	return false
}

// ActionMap maps each risk level to what the operator wants done.
//
// A level with no entry defaults to allow. That is the conservative default
// for a control that costs money and can be wrong: an operator opts into
// blocking a tier by naming it.
type ActionMap map[RiskLevel]Action

func (m ActionMap) actionFor(level RiskLevel) Action {
	if a, ok := m[level]; ok && a != "" {
		return a
	}
	return ActionAllow
}

// Config assembles an Evaluator.
type Config struct {
	// Rule names this analyzer in verdicts and audit records.
	Rule string

	// Provider performs the classification. Required.
	Provider Provider

	// Actions maps risk to enforcement.
	Actions ActionMap

	// Approvals names the approver of each held level that has one. A held
	// level absent here files under the lane's approval rule. A level here
	// must map to ActionRequireReview; an ai_agent one needs a Provider
	// that is a ToolCaller.
	Approvals map[RiskLevel]Approval

	// Listener is the connection name the approval agent reads.
	Listener string

	// Observing is set on an observe-mode lane. The approval agent is then
	// not called: its hold denies, and policy.Observe records would_deny.
	Observing bool

	// RecordRedact rewrites the approval, hand-off and rule agents' prose
	// (reasons, and the definitions and errors of AI rules) before the
	// audit record keeps it, with the build's detector whatever the send
	// mode. Nil keeps no free text from any of them.
	RecordRedact func(string) string

	// Trigger narrows what is classified. A zero Trigger classifies
	// nothing, which makes a misconfigured rule silent rather than
	// expensive.
	Trigger Trigger

	// Message overrides the model's Title and Explanation in the denial the
	// user reads. Empty uses them, which is the more useful default: it
	// tells the developer what the classifier objected to.
	Message string

	// Guidance replaces the default risk guidance in the system prompt.
	// Empty uses PromptGuidance.
	//
	// It replaces the GUIDANCE only. BuildSystemPrompt appends the output
	// contract regardless, so no configuration can drop the
	// never-quote-a-literal rule or the call-one-tool instruction.
	Guidance string

	// Timeout bounds one classification. Zero uses DefaultTimeout.
	Timeout time.Duration

	// ReviewTimeout bounds one approval filing when it is longer than
	// Timeout. Zero uses DefaultReviewTimeout. A claim or a settle keeps
	// Timeout: only a filing waits for the plane's routing.
	ReviewTimeout time.Duration

	// MaxRetries is how many times a classification is re-sent after a
	// retryable provider answer (408, 429, 500, 502, 503, 504). Zero sends
	// once. Every attempt shares Timeout, so retries never hold a
	// connection longer than one call could. A retry is not charged to
	// MaxCalls or the rate limit: those count classifications, and
	// providers do not bill a refused request.
	MaxRetries int

	// FailOpen allows a statement whose classification failed.
	//
	// Default false matches the policy package's convention, but the
	// sidecar config defaults it to TRUE, and deliberately: a classifier
	// that takes the database down when a provider has an outage is worse
	// than no classifier. The divergence is stated here so a library caller
	// choosing false is choosing it knowingly.
	FailOpen bool

	// MaxInputBytes bounds the content sent per statement. Zero uses
	// DefaultMaxInputBytes.
	MaxInputBytes int

	// CacheSize and CacheTTL configure the verdict cache. Either zero
	// disables it.
	CacheSize int
	CacheTTL  time.Duration

	// MaxCalls bounds classifications charged to this rule's budget for
	// the life of the Budget. Zero means unbounded.
	//
	// An Evaluator is shared across connections, so this is a process-wide
	// budget rather than a per-connection one. It is a backstop against a
	// pathological workload, not a quota. The counter it bounds may be
	// shared through Budget, in which case it also spans evaluator
	// generations.
	MaxCalls int

	// RateLimit bounds how fast the budget is spent. The zero value is no
	// limit. A call has to pass MaxCalls AND the rate; a call the rate
	// refuses hands its MaxCalls slot back, so throttling never spends the
	// lifetime budget.
	RateLimit RateLimit

	// OnRateLimit is told when the rate limit starts refusing calls
	// (limited true) and when it grants one again (limited false, with how
	// many it refused meanwhile). Edges only, so a throttled lane logs two
	// lines rather than one per statement. Nil reports nothing.
	OnRateLimit func(limited bool, refused int64)

	// OnCall is told about every classification sent to the provider,
	// after its last attempt. Nil reports nothing.
	OnCall func(Call)

	// OnOutcome is told what happened to every eligible statement, cache
	// hits and skips included. Nil reports nothing.
	OnOutcome func(Outcome)

	// Budget optionally supplies the purse itself. A hot reload that
	// rebuilds an evaluator hands the replacement the SAME Budget, so the
	// draining generation and the new one together never exceed MaxCalls
	// or the rate; independent budgets would let each generation spend in
	// full. Nil allocates a private one.
	Budget *Budget

	// Redact rewrites content before it leaves the process. Nil sends the
	// statement as-is.
	Redact func(string) string

	// Review files a statement for human approval and answers about the
	// review while the statement waits. It is what ActionRequireReview
	// calls.
	//
	// Injected rather than built here because the backend is the control
	// plane, whose URL and token the daemon resolves: that package imports
	// this one and must not be imported back.
	//
	// Nil files nothing and DENIES at once. An observed lane is built
	// without one, so a dry run records what it would have held without
	// paging or waiting on a human, and a lane that reached no control plane
	// fails closed rather than forwarding what it promised to hold.
	Review Reviewer

	// ReviewMode decides what a PENDING review does to its statement. Empty
	// is ReviewHold.
	ReviewMode ReviewMode

	// MatchIgnore names the HTTP body fields a review match skips. Empty
	// files the exact bytes.
	MatchIgnore []MatchIgnore

	// ReturnNext is what an agent does before it resends a statement a
	// return-mode denial refused, such as the MCP tool to wait on. The
	// daemon supplies it because this package does not know which tools
	// the process serves. Empty keeps the plain retry message.
	ReturnNext string

	// Handoffs configures each risk level whose action is ActionHandoff.
	// Such a level needs an entry here and a Provider that is a
	// ToolCaller; an entry for a level with another action is refused.
	Handoffs map[RiskLevel]Handoff

	// Rules are the AI rule options per risk level (ENG-662): the
	// guardrails and data masking rules the AI may apply to a statement it
	// rated, or create for it. Valid on allow, warn, require_review and
	// ai-handoff levels; New refuses an entry on any other action. Such
	// a level needs a Provider that is a ToolCaller.
	Rules map[RiskLevel]LevelRules

	// CompileGuardrail compiles one guardrail the AI creates, the way the
	// lane compiles a config rule. Nil uses policy.NewRules, which refuses
	// a pii rule.
	CompileGuardrail func(policy.Rule) (policy.Evaluator, error)

	// CompileLibraryGuardrail compiles one existing guardrail a level
	// offers. Nil uses CompileGuardrail. Apart because a library rule is
	// not new authoring: the lane may compile it as it always has, while a
	// created rule gets every check a rule written today gets.
	CompileLibraryGuardrail func(policy.Rule) (policy.Evaluator, error)

	// CompileMask compiles one data masking rule, existing or AI-created,
	// the way the lane compiles a config rule. Required when a level has
	// mask options.
	CompileMask func(definition json.RawMessage) (policy.ResponseMask, error)

	// OnRuleInvalid is told about every rule the AI created that failed
	// validation, so the operator sees it beside the audit record. err is
	// the error as the record keeps it (RecordRedact), never the raw one,
	// which quotes the agent's arguments. Nil reports nothing.
	OnRuleInvalid func(level RiskLevel, kind string, err error)

	// Only lanes whose codec implements a check run one.
	ResourceCheck bool

	OnResourceCheck func(ResourceCheckEvent)
}

// Evaluator classifies statements and turns verdicts into policy decisions.
//
// It implements policy.Evaluator, so it composes into a policy.Chain after
// the local rules and OPA. That ordering is what makes it affordable: a
// statement a free local rule already denies never reaches the model.
type Evaluator struct {
	cfg   Config
	cache *cache

	// prompt is the assembled system prompt: the rule's guidance (or the
	// default) plus the immutable output contract. Built once, because it
	// is identical for every statement this rule ever classifies.
	prompt string

	// promptKey fingerprints the prompt into the cache key. Without it, a
	// deploy that rewords the guidance would keep serving verdicts the OLD
	// prompt produced until the TTL expired, and an operator watching for
	// their change to take effect would see nothing.
	promptKey string

	// agentPrompts is the approval agent's system prompt per ai_agent
	// level, built once like prompt.
	agentPrompts map[RiskLevel]string

	// handoffs is the runtime form of Config.Handoffs, per ai-handoff
	// level.
	handoffs map[RiskLevel]*handoffLevel

	// pins keeps the hand-off decisions whose hold was filed.
	pins *handoffPins
	// ruleLevels is the runtime form of Config.Rules, per level with at
	// least one rule tool.
	ruleLevels map[RiskLevel]*ruleLevel

	// reviewWait and reviewPoll pace a hold's wait. Fields rather than the
	// constants read directly, so a test can shorten them; nothing outside
	// the package can.
	reviewWait time.Duration
	reviewPoll time.Duration

	// retryBase and retryCap pace retries. Fields for the same reason.
	retryBase time.Duration
	retryCap  time.Duration

	// holds reports that some risk level on this lane holds for approval,
	// by a human or by the approval agent.
	//
	// It is read where a statement could NOT be classified (a spent
	// budget, a provider that did not answer), because on a holding lane
	// those cannot fall through to the caller's fail-open preference. Kept
	// as a field rather than re-scanned per statement: the action map is
	// fixed at construction.
	holds bool

	budget      *Budget
	denied      atomic.Int64
	errs        atomic.Int64
	rateLimited atomic.Int64

	// budgetLogged ensures the "budget exhausted" line is logged once
	// rather than on every statement after the limit.
	budgetLogged sync.Once
	onBudget     func()

	facts *ttlCache[tableEntry]
	plans *ttlCache[planEntry]
}

// New builds an Evaluator.
func New(cfg Config) (*Evaluator, error) {
	if cfg.Provider == nil {
		return nil, fmt.Errorf("sidecar/analyzer: no provider configured")
	}
	if cfg.Rule == "" {
		cfg.Rule = "ai_analysis"
	}
	if cfg.Timeout <= 0 {
		cfg.Timeout = DefaultTimeout
	}
	if cfg.ReviewTimeout <= 0 {
		cfg.ReviewTimeout = DefaultReviewTimeout
	}
	if cfg.MaxInputBytes <= 0 {
		cfg.MaxInputBytes = DefaultMaxInputBytes
	}
	if cfg.MaxRetries < 0 {
		return nil, fmt.Errorf("sidecar/analyzer: max retries %d is negative", cfg.MaxRetries)
	}
	if !cfg.ReviewMode.Valid() {
		return nil, fmt.Errorf("sidecar/analyzer: unknown approval mode %q", cfg.ReviewMode)
	}
	for i, m := range cfg.MatchIgnore {
		if err := m.Validate(); err != nil {
			return nil, fmt.Errorf("sidecar/analyzer: match_ignore[%d] %w", i, err)
		}
	}
	if err := cfg.RateLimit.validate(); err != nil {
		return nil, err
	}
	if err := cfg.Trigger.validate(); err != nil {
		return nil, err
	}
	holds := false
	// A copy in the canonical spelling, so the caller's map keeps what it
	// wrote and Evaluate compares and records one value per behaviour.
	var actions ActionMap
	if cfg.Actions != nil {
		actions = make(ActionMap, len(cfg.Actions))
	}
	for level, action := range cfg.Actions {
		if !level.Valid() {
			return nil, fmt.Errorf("sidecar/analyzer: unknown risk level %q", level)
		}
		if !action.Valid() {
			return nil, fmt.Errorf("sidecar/analyzer: unknown action %q for risk %q", action, level)
		}
		action = action.Canonical()
		if action == ActionRequireReview {
			holds = true
		}
		actions[level] = action
	}
	cfg.Actions = actions
	var agentPrompts map[RiskLevel]string
	for level, ap := range cfg.Approvals {
		if actions.actionFor(level) != ActionRequireReview {
			return nil, fmt.Errorf("sidecar/analyzer: risk %q names approver %q and does not hold", level, ap.Approver)
		}
		switch ap.Approver {
		case ApproverHuman:
		case ApproverAIAgent:
			if _, ok := cfg.Provider.(ToolCaller); !ok {
				return nil, fmt.Errorf("sidecar/analyzer: provider %q cannot run the approval agent "+
					"that risk %q names", cfg.Provider.Name(), level)
			}
			if agentPrompts == nil {
				agentPrompts = map[RiskLevel]string{}
			}
			agentPrompts[level] = BuildApprovalPrompt(ap.Prompt)
		default:
			return nil, fmt.Errorf("sidecar/analyzer: unknown approver %q for risk %q", ap.Approver, level)
		}
	}
	handoffs, err := newHandoffs(cfg, actions)
	if err != nil {
		return nil, err
	}
	for _, h := range handoffs {
		// A level whose agent can select a hold holds, for the reasons
		// the field gives.
		if slices.Contains(h.allowed, ActionRequireReview) {
			holds = true
		}
	}
	ruleLevels, err := newRuleLevels(cfg, actions)
	if err != nil {
		return nil, err
	}
	prompt := buildSystemPrompt(cfg.Guidance, cfg.ResourceCheck)
	budget := cfg.Budget
	if budget == nil {
		budget = new(Budget)
	}
	return &Evaluator{
		cfg:          cfg,
		cache:        newCache(cfg.CacheSize, cfg.CacheTTL),
		prompt:       prompt,
		promptKey:    fingerprint(prompt),
		agentPrompts: agentPrompts,
		handoffs:     handoffs,
		pins:         newHandoffPins(),
		ruleLevels:   ruleLevels,
		holds:        holds,
		budget:       budget,
		reviewWait:   ReviewWait,
		reviewPoll:   reviewPoll,
		retryBase:    retryBase,
		retryCap:     retryCap,
		facts:        newTTLCache[tableEntry](checkCacheSize, checkTTL),
		plans:        newTTLCache[planEntry](checkCacheSize, checkTTL),
	}, nil
}

// Evaluate implements policy.Evaluator.
//
// The interface gives no context, so the deadline comes from the configured
// timeout. That matches how policy.OPAClient already behaves: the caller's
// cancellation does not reach here, and the timeout is what bounds a stalled
// provider's hold on the connection.
func (e *Evaluator) Evaluate(stmt inspect.Statement) policy.Verdict {
	return e.EvaluateWith(stmt, nil)
}

// TelemetryStage implements policy.Staged: the model-backed evaluator is
// its own stage in a statement's latency, apart from the local rules and
// OPA it sits between.
func (e *Evaluator) TelemetryStage() (telemetry.Stage, string) {
	return telemetry.StageAnalyzer, ""
}

// EvaluateWith implements policy.ContextualEvaluator.
//
// It reads one thing from the context and writes one. A gate-phase policy
// that asked for this source replaces the rule's configured trigger, which is
// what lets an operator move the "is this worth a model call" question out of
// YAML and into the Rego their InfoSec team already owns.
//
// The facts it establishes travel the other way, as a policy.Finding the
// Chain carries to whatever decides next. That hop is the entire connection
// between the model and OPA: neither has any idea the other exists.
func (e *Evaluator) EvaluateWith(stmt inspect.Statement, ec *policy.EvalContext) (out policy.Verdict) {
	// The provider call runs under ConnCtx's VALUES and not its
	// cancellation: the stage span rides to the model endpoint as a
	// traceparent, while the deadline stays the configured timeout, as
	// the comment on Evaluate says. The hold, which does read ConnCtx's
	// cancellation, takes it from ec itself.
	ctx := context.Background()
	if ec != nil && ec.ConnCtx != nil {
		ctx = context.WithoutCancel(ec.ConnCtx)
	}
	c := e.classify(ctx, stmt, ec)
	status, res := c.status, c.res
	if status == "" {
		// Not eligible: a response frame, a protocol with no builder.
		// Reporting would put a finding on rows where no analyzer could
		// ever have run, which reads as a failure rather than as absence.
		return policy.Verdict{}
	}

	level, action := RiskLevel(""), Action("")
	if status == StatusOK || status == StatusCached || status == StatusModelRefused {
		level = res.RiskLevel
		action = e.cfg.Actions.actionFor(level)
	}
	owns := ownsTrail(ec, level, status == StatusModelRefused)
	if status == StatusModelRefused {
		if e.refusalLoosens(level, action) {
			action = ActionBlock
		}
		if action == ActionDefer && e.failsClosed() && ec != nil {
			ec.DecisionRequired = Source
		}
		// The proxy logs the refusal, as it did when it was an error.
		defer func() {
			if refusalOf(out.Err) == nil {
				out.Err = errors.Join(out.Err, c.err)
			}
		}()
	}
	switch {
	case status == StatusRefused:
		e.observe(status, "", ActionBlock)
	case action == ActionHandoff:
		// Observed below, with the action the hand-off resolved to.
	default:
		e.observe(status, level, action)
	}
	e.report(ec, findingStatus(status), statusReason(status), level, res.refusal)
	// The trail's ai_status is the folded one, not this evaluation's own.
	// Chain merges annotations last-write-wins, so writing our own word
	// would let a second analyzer that answered overwrite a first one's
	// throttling or outage, leaving the record at "ok" while the policy
	// was told "unavailable".
	trail := trailStatus(ec, status)
	if !owns && trail == StatusModelRefused {
		// The trail names the analyzer that refused, as its title and level do.
		if rule, ok := ec.Annotations[MetadataAIRule]; ok {
			defer func() {
				if out.Annotations != nil {
					out.Annotations[MetadataAIRule] = rule
				}
			}()
		}
	}

	switch status {
	case StatusRefused:
		// send=refuse: the statement carries a detected entity and must
		// not be transmitted. Denying locally costs nothing and is the
		// only outcome consistent with the setting; allowing would leak
		// nothing but would also mean the operator's "refuse" did nothing.
		e.denied.Add(1)
		msg := e.cfg.Message
		if msg == "" {
			msg = "statement contains sensitive data and cannot be risk-analyzed"
		}
		v := policy.Deny(e.cfg.Rule, msg)
		v.Source = policy.SourceAnalyzer
		v.Annotations = e.notes(trail, "", string(ActionBlock))
		return v

	case StatusError:
		// failure() decides whether this denies. Either way the status
		// travels, so a decide-phase policy can refuse a statement the
		// model never saw instead of reading a missing level as low.
		v := e.failure(c.err)
		v.Annotations = e.notes(trail, "", "")
		return v

	case StatusBudget, StatusRateLimited:
		// A spent budget is not a provider failure, and on a lane that
		// only warns or blocks it falls through to allow like an
		// unmatched trigger does. A lane that HOLDS cannot: no
		// classification means no risk level, and forwarding on a
		// missing level would retire the human gate the moment
		// max_calls ran out and leave it retired until a restart, or
		// open it for every statement a spike pushed past the rate.
		if e.holds {
			what := "the risk analysis budget is spent"
			if status == StatusRateLimited {
				what = "the risk analysis rate limit is reached"
			}
			return e.denyUnclassified(trail,
				what+" and this lane holds statements for approval")
		}
		return policy.Verdict{Annotations: e.notes(trail, "", "")}

	case StatusSkipped:
		// The trigger did not match, or the statement carries nothing to
		// classify. Both are the operator's own narrowing, so this is
		// the same outcome as a lane with no analyzer.
		return policy.Verdict{Annotations: e.notes(trail, "", "")}
	}

	// The risk level rides on every classified statement, allowed or not.
	// store.SessionRecord.RiskLevel folds these max-wins into a per-session
	// verdict, and a session whose risk only ever showed up on denials
	// would report clean right up until something got blocked.
	//
	// Title and explanation are model prose that can quote the statement: a
	// sink that redacts statements drops the explanation (audit.SinkOptions).
	notes := e.notes(trail, string(level), string(action))
	if owns {
		var prior map[string]string
		if ec != nil {
			prior = ec.Annotations
		}
		e.record(notes, c, prior)
		if ec != nil && level.rank() == RiskLevel(prior[MetadataRiskLevel]).rank() {
			// A refusal at the level another analyzer set: the merge keeps
			// the incumbent's action on a tie, so this clears it.
			delete(ec.Annotations, MetadataRiskLevel)
			delete(ec.Annotations, MetadataAction)
		}
	}

	if action == ActionHandoff {
		// risk_action stays ai-handoff; the decision and its reason ride
		// beside it. The outcome reports the decision, the agent's or the
		// fail-safe. A cached decision is reused, but a hold it selects
		// still runs for this statement.
		//
		// The agent runs here, not deferred through ec.RequestReview like
		// the approval agent, so a statement a later rule denies still
		// spends its call. Its decision selects whether a hold exists at
		// all: the decide phase must see that hold as input.review, and a
		// hold asked for from inside a Resolve is never run, which would
		// forward a statement the agent held.
		d := e.handoff(ctx, stmt, ec, level, c, false)
		e.observe(status, level, d.action)
		return e.applyHandoff(ctx, stmt, ec, notes, level, c, d)
	}

	if e.ruleLevels[level] != nil {
		// The rule turn runs before the hold, so an AI guardrail that
		// matches ends the statement with nothing filed, and an AI mask
		// is attached before anyone approves the statement.
		if v, ok := e.enforceRules(stmt, ec, notes, e.ruleTurn(ctx, stmt, ec, level, c)); !ok {
			return v
		}
	}

	if action == ActionRequireReview {
		// A CACHED verdict reaches here like any other. The cache
		// collapses classifications, not approvals: the statement in
		// front of us has not been released, whatever a previous one of
		// the same shape cost.
		return e.requestApproval(stmt, ec, notes, level, c, e.cfg.Approvals[level].Approver,
			e.agentPrompts[level], false, pinRef{})
	}

	if action != ActionBlock {
		// Allow, warn and defer all forward. They differ in the record,
		// and defer differs in who decides next: the level is in the
		// finding, so a decide-phase policy sees it and answers.
		return policy.Verdict{Annotations: notes}
	}

	e.denied.Add(1)
	v := policy.Deny(e.cfg.Rule, e.denyMessage(c))
	v.Source = policy.SourceAnalyzer
	v.Annotations = notes
	v.Detail = e.blockDetail(c)
	v.RedactedMessage = e.redactedDenyMessage(c)
	return v
}

const refusedByRiskAnalysis = "refused by risk analysis"

// denyMessage is the lane's message, else the model's title for the content
// it read, else fixed text: a verdict cached from other values can quote them.
func (e *Evaluator) denyMessage(c classified) string {
	switch {
	case e.cfg.Message != "":
		return e.cfg.Message
	case c.judgedTitle() != "":
		return c.judgedTitle()
	}
	return refusedByRiskAnalysis
}

// redactedDenyMessage replaces denyMessage in a sink that redacts statements
// when it is the model's title. Empty when denyMessage is already fixed text.
func (e *Evaluator) redactedDenyMessage(c classified) string {
	if e.cfg.Message != "" || c.judgedTitle() == "" {
		return ""
	}
	return refusedByRiskAnalysis
}

// judgedTitle is the model's title for the content it read. A verdict cached
// from other values has none, so no agent or client reads their values.
func (c classified) judgedTitle() string {
	if c.res.Title == "" || !c.judgedHere() {
		return ""
	}
	return c.res.Title
}

const maxDetailBytes = 1024

// blockDetail is the explanation a block sends to the client: one line, no
// control or format characters (bidi, zero width). Empty when the lane sets
// its own message, or when the verdict is cached from content with other
// values.
func (e *Evaluator) blockDetail(c classified) string {
	if e.cfg.Message != "" || !c.judgedHere() {
		return ""
	}
	s := strings.Join(strings.FieldsFunc(c.res.Explanation, func(r rune) bool {
		return unicode.IsSpace(r) || unicode.IsControl(r) || unicode.Is(unicode.Cf, r)
	}), " ")
	if len(s) <= maxDetailBytes {
		return s
	}
	const cutMark = "..."
	cut := maxDetailBytes - len(cutMark)
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + cutMark
}

// requestApproval holds a statement under its approver: the approval agent
// with agentPrompt, a person who approves the level (human), or a person
// under the lane's approval rule (""). handoff marks a hold the hand-off
// agent selected, and pin is what its filing pins.
func (e *Evaluator) requestApproval(stmt inspect.Statement, ec *policy.EvalContext, notes map[string]string,
	level RiskLevel, c classified, approver Approver, agentPrompt string, handoff bool, pin pinRef) policy.Verdict {
	ctx := withHoldDetail(connContext(ec), HoldDetail{
		Rule:        e.cfg.Rule,
		RiskLevel:   level,
		Title:       c.res.Title,
		Explanation: c.res.Explanation,
	})
	if handoff {
		ctx = withViaHandoff(ctx)
	}
	switch approver {
	case ApproverAIAgent:
		res := c.res
		res.Title = c.judgedTitle()
		return e.requestAgentApproval(ctx, stmt, ec, notes, level, res, c.text, agentPrompt)
	case ApproverHuman:
		ctx = withFiledPrincipal(withFiledLevel(ctx, level), principal(ec))
	}
	return e.requestHold(ctx, stmt, ec, notes, pin)
}

// connContext returns the context of the connection the statement arrived on,
// or Background for a caller that supplied none. Only the hold reads it: a
// classification is bounded by Timeout and costs the same whether or not
// anybody is still waiting for it.
func connContext(ec *policy.EvalContext) context.Context {
	if ec == nil || ec.ConnCtx == nil {
		return context.Background()
	}
	return ec.ConnCtx
}

// report writes this rule's outcome onto the shared context.
//
// The fold is the analyzer's own, not the Chain's, because only the analyzer
// knows how two of its verdicts combine: the most degraded status wins so a
// second rule that succeeded cannot hide the first one's outage, and among
// equally answered ones the HIGHEST risk wins so a rule rating a statement
// low cannot erase one that rated it high.
//
// A degraded fold carries NO level, whichever order the rules ran in. The
// alternative was tempting (one rule errored, another did say "high", so
// report both), but it makes the result depend on evaluation order and it
// breaks the invariant a policy relies on: Answered() false means there is
// nothing here to read. The level is not lost, because the risk_level
// ANNOTATION is a separate channel that keeps the highest seen; the audit
// record still shows the high while the policy is told that this source
// could not finish.
//
// A model refusal wins over every other finding, in either order, and carries
// refusal_category beside its level. It stands for high, so the policy reads
// the strictest answer; a skipped or degraded rule must not hide it.
func (e *Evaluator) report(ec *policy.EvalContext, status, reason string, level RiskLevel, refusal *RefusalError) {
	if ec == nil {
		return
	}
	f := policy.Finding{
		Source: Source,
		Rule:   e.cfg.Rule,
		Status: status,
		Reason: reason,
	}
	if level != "" {
		f.Values = map[string]any{"risk_level": string(level)}
		if refusal != nil {
			f.Values["refusal_category"] = refusal.categoryValue()
		}
	}

	if prev, ok := ec.Finding(Source); ok {
		switch {
		case prev.Reason == StatusModelRefused:
			f = prev
		case reason == StatusModelRefused:
		case policy.FindingRank(prev.Status) > policy.FindingRank(f.Status):
			f = prev
		case policy.FindingRank(prev.Status) == policy.FindingRank(f.Status) &&
			prevLevel(prev).rank() >= level.rank():
			f = prev
		}
		if !f.Answered() {
			f.Values = nil
		}
	}
	if ec.Findings == nil {
		ec.Findings = make(map[string]policy.Finding, 1)
	}
	ec.Findings[Source] = f
}

// trailStatus is the ai_status an evaluation writes: the word behind the
// finding report folded, most degraded first, across every analyzer on the
// statement. Without a context there is nothing to fold with.
func trailStatus(ec *policy.EvalContext, status string) string {
	f, ok := ec.Finding(Source)
	if !ok {
		return status
	}
	if f.Reason != "" {
		return f.Reason
	}
	return f.Status
}

func prevLevel(f policy.Finding) RiskLevel {
	s, _ := f.Values["risk_level"].(string)
	return RiskLevel(s)
}

// notes builds the annotation set for one evaluation.
//
// The rule name is always present so a lane with two ai_analysis rules can be
// read; level and action are present only where they mean something, because
// a risk_action beside no level describes a mapping nothing performed.
func (e *Evaluator) notes(status, level, action string) map[string]string {
	notes := map[string]string{
		MetadataAIStatus: status,
		MetadataAIRule:   e.cfg.Rule,
	}
	if level != "" {
		notes[MetadataRiskLevel] = level
	}
	if action != "" {
		notes[MetadataAction] = action
	}
	return notes
}

const maxTitleBytes = 256

var recordKeys = []string{
	MetadataAITitle, MetadataAIExplanation,
	MetadataResourceCheck, MetadataResourceCheckStatus, MetadataResourceCheckMS, MetadataResourceCheckReason,
}

// recordProse redacts the model's title and reasoning for the trail with
// Config.RecordRedact, as the agents' prose. Without it the trail keeps neither.
func (e *Evaluator) recordProse(res *Result) {
	redact := e.cfg.RecordRedact
	if redact == nil {
		return
	}
	if res.Title != "" {
		res.recordTitle = Truncate(redact(res.Title), maxTitleBytes)
	}
	if res.Explanation != "" {
		res.recordExplanation = Truncate(redact(res.Explanation), maxAgentReasonBytes)
	}
}

// record adds the model's title and reasoning and the resource check. A key
// that an earlier analyzer wrote and this one does not is blanked, so the
// trail holds one decision.
func (e *Evaluator) record(notes map[string]string, c classified, prior map[string]string) {
	vals := make(map[string]string, len(recordKeys))
	if (c.res.recordTitle != "" || c.res.recordExplanation != "") && c.judgedHere() {
		if c.res.recordTitle != "" {
			vals[MetadataAITitle] = c.res.recordTitle
		}
		if c.res.recordExplanation != "" {
			vals[MetadataAIExplanation] = c.res.recordExplanation
		}
	}
	c.check.write(vals)
	for _, k := range recordKeys {
		if v, ok := vals[k]; ok {
			notes[k] = v
		} else if _, ok := prior[k]; ok {
			notes[k] = ""
		}
	}
}

// ownsTrail reports whether this evaluation's title, rule and action describe
// the statement: its level replaces the one on it, by the rule of
// policy.mergeAnnotations, or it is a refusal at a level no refusal set.
func ownsTrail(ec *policy.EvalContext, level RiskLevel, refused bool) bool {
	if ec == nil {
		return true
	}
	prior := RiskLevel(ec.Annotations[MetadataRiskLevel]).rank()
	return level.rank() > prior ||
		refused && level.rank() == prior && ec.Annotations[MetadataAIStatus] != StatusModelRefused
}

// wanted reports whether this statement should be classified.
//
// A gate-phase policy that named this source overrides the configured trigger
// in BOTH directions. Widening only would make the gate a second trigger
// ORed with the first, and an operator who moved the decision into Rego would
// find their YAML still forcing calls they told Rego to skip.
func (e *Evaluator) wanted(stmt inspect.Statement, ec *policy.EvalContext) bool {
	if want, stated := ec.WantsRun(Source); stated {
		return want
	}
	return e.cfg.Trigger.matches(stmt)
}

// classified is what classify found for one statement.
type classified struct {
	res Result

	// text is the content that was (or would have been) sent, after
	// redaction. The agents read it.
	text string

	status string
	err    error

	// key is the cache key of an ok or cached classification. The
	// hand-off decisions live on its entry.
	key string

	check checkRecord

	// memo is the connection's prepared-statement memo, nil for other
	// statements. It keys on the database and the exact text, not the shape.
	memo    *cache
	textKey string
}

// judgedHere reports that the model read this content, not other values
// that share its cache entry.
func (c classified) judgedHere() bool {
	return c.res.judged == sha256.Sum256([]byte(c.text))
}

// classify runs the trigger, cache, budget and provider for one statement.
//
// It returns what happened as one of the policy.AIStatus values. Only ok and
// cached come with a usable Result and the content text that was (or would
// have been) sent; the agents read that text. Only error comes with a
// non-nil error. An empty status means the analyzer was never eligible to
// look at this statement, which is different from having looked and declined.
func (e *Evaluator) classify(
	ctx context.Context,
	stmt inspect.Statement,
	ec *policy.EvalContext,
) classified {
	// Requests only. A response verdict cannot prevent anything: for a
	// write the damage is already done, and read-side exposure is masking's
	// job, which is cheaper and already runs.
	if stmt.Direction != inspect.FromClient {
		return classified{}
	}
	builder, ok := BuilderFor(stmt.Protocol)
	if !ok {
		return classified{}
	}
	switch stmt.Metadata[inspect.MetadataPrepared] {
	case inspect.PreparedRelease:
		preparedMemo(e, stmt, ec).unpin(preparedKey(e.promptKey, stmt))
		return classified{}
	case inspect.PreparedReset:
		return classified{}
	}

	// The trigger runs before the builder, because building content
	// normalizes and truncates the whole statement and the common case on a
	// database lane is a trigger that does not match.
	if !e.wanted(stmt, ec) {
		return classified{status: StatusSkipped}
	}
	content, ok := builder.Build(stmt, e.cfg.MaxInputBytes)
	if !ok {
		return classified{status: StatusSkipped}
	}

	// Redaction runs BEFORE the cache, deliberately. The cache keys on the
	// statement's SHAPE (literals stripped for SQL), so a sensitive literal
	// can share a key with a clean statement that already seeded a verdict.
	// send: refuse promises that content carrying a detected entity is
	// refused in-process — every statement, not every cache miss — so the
	// scan is the one per-statement cost a cache hit cannot skip. For
	// redacted mode a hit transmits nothing, but the same ordering keeps
	// one rule for where the callback runs.
	text := content.Text
	if e.cfg.Redact != nil {
		text = e.cfg.Redact(text)
		if text == RefuseSentinel {
			return classified{status: StatusRefused}
		}
	}

	cacheKey := e.promptKey + ":" + content.CacheKey
	memo, textKey := preparedMemo(e, stmt, ec), preparedKey(e.promptKey, stmt)
	block, check := e.resourceBlock(ctx, stmt, ec)
	if block != "" {
		text += "\n\n" + block
		cacheKey += ":" + fingerprint(block)
		memo = nil
	}
	if stmt.Metadata[inspect.MetadataPrepared] == inspect.PreparedPrepare {
		memo.pin(textKey)
	}
	if res, hit := memo.get(textKey); hit {
		return classified{res: res, text: text, status: StatusCached, key: cacheKey, memo: memo, textKey: textKey, check: check}
	}
	if cached, hit := e.cache.get(cacheKey); hit {
		memo.put(textKey, cached)
		return classified{res: cached, text: text, status: StatusCached, key: cacheKey, memo: memo, textKey: textKey, check: check}
	}
	// Reserve a slot atomically, against max_calls and the rate together.
	//
	// One Evaluator is shared by every connection on the lane, so reading a
	// counter and incrementing it in two steps leaves a window where every
	// goroutine in flight reads the same under-budget value and every one of
	// them calls the provider. A budget of 100 becomes 100 plus however many
	// connections were concurrent, which is exactly the runaway the budget
	// exists to bound. Budget.take decides both under one lock and counts
	// only granted calls, so Stats.Calls is the number of provider calls
	// made, which is the number that tracks the bill.
	status, edge, refused := e.budget.take(e.cfg.MaxCalls, e.cfg.RateLimit)
	if edge != edgeNone && e.cfg.OnRateLimit != nil {
		e.cfg.OnRateLimit(edge == edgeStarted, refused)
	}
	switch status {
	case StatusBudget:
		e.budgetLogged.Do(func() {
			if e.onBudget != nil {
				e.onBudget()
			}
		})
		return classified{status: StatusBudget}
	case StatusRateLimited:
		e.rateLimited.Add(1)
		return classified{status: StatusRateLimited}
	}

	callCtx, cancel := context.WithTimeout(ctx, e.cfg.Timeout)
	defer cancel()

	res, err := e.call(callCtx, text)
	if r := refusalOf(err); r != nil {
		// Not cached: the next statement of this shape asks the model again.
		ref := refusalResult(r, RiskHigh)
		ref.judged = sha256.Sum256([]byte(text))
		return classified{res: ref, text: text, status: StatusModelRefused, err: err, check: check}
	}
	if err != nil {
		e.errs.Add(1)
		return classified{status: StatusError, err: err}
	}

	r := *res
	r.judged = sha256.Sum256([]byte(text))
	e.recordProse(&r)
	e.cache.put(cacheKey, r)
	memo.put(textKey, r)
	return classified{res: r, text: text, status: StatusOK, key: cacheKey, memo: memo, textKey: textKey, check: check}
}

// failure renders a classification error according to the fail mode.
//
// The shape matches policy.OPAClient.failure exactly: fail-open returns a
// non-denying verdict carrying Err, so policy.Chain accumulates the error
// instead of swallowing it, and the statement's audit record still shows that
// the analyzer could not answer.
//
// FailOpen does not reach a lane that holds. The setting says an operator
// would rather pass traffic than lose a database to a model vendor's outage;
// it was never an answer about a statement a human was supposed to see, and
// reading it as one would turn every outage into a bypass of the approval.
//
// UnavailableMessage starts every such denial, so a client (the CLI demo's
// tour) can tell it from a rule's.
func (e *Evaluator) failure(err error) policy.Verdict {
	if !e.failsClosed() {
		return policy.Verdict{Err: err}
	}
	msg := UnavailableMessage + "; denying"
	if e.holds {
		msg = UnavailableMessage + " and this lane holds statements for " +
			"approval; denying"
	}
	return policy.Verdict{
		Denied:  true,
		Message: msg,
		Rule:    e.cfg.Rule,
		Source:  policy.SourceAnalyzer,
		Err:     err,
	}
}

// failsClosed reports that failure denies.
func (e *Evaluator) failsClosed() bool {
	return !e.cfg.FailOpen || e.holds
}

// refusalLoosens reports that a refusal under action would forward what
// failure denies. A hand-off reads as its fail-safe: no agent is asked.
func (e *Evaluator) refusalLoosens(level RiskLevel, action Action) bool {
	if h := e.handoffs[level]; action == ActionHandoff && h != nil {
		action = h.failSafe()
	}
	return (action == ActionAllow || action == ActionWarn) && e.failsClosed()
}

// denyUnclassified refuses a statement no level could be established for, on
// a lane whose levels include a hold.
//
// The annotation records block, because blocking is what happened: nothing
// was filed and no human will see this statement. Writing require_review
// there would put a review in the trail that does not exist.
func (e *Evaluator) denyUnclassified(status, reason string) policy.Verdict {
	e.denied.Add(1)
	v := policy.Deny(e.cfg.Rule, reason+"; denying")
	v.Source = policy.SourceAnalyzer
	v.Annotations = e.notes(status, "", string(ActionBlock))
	return v
}

// Stats reports what the analyzer has done. It backs the usage event, which
// reports each window's calls, failures, denials and rate-limited statements.
type Stats struct {
	Calls       int64  `json:"calls"`
	Denied      int64  `json:"denied"`
	Errors      int64  `json:"errors"`
	RateLimited int64  `json:"rate_limited"`
	CacheHits   uint64 `json:"cache_hits"`
	CacheMisses uint64 `json:"cache_misses"`
}

// Stats returns a snapshot.
func (e *Evaluator) Stats() Stats {
	hits, misses := e.cache.stats()
	return Stats{
		Calls:       e.budget.calls.Load(),
		Denied:      e.denied.Load(),
		Errors:      e.errs.Load(),
		RateLimited: e.rateLimited.Load(),
		CacheHits:   hits,
		CacheMisses: misses,
	}
}

// CallsKey identifies the counter behind Stats.Calls. Evaluators built with
// one Config.Budget share it, so across a reload the old and new instance
// of one lane report the SAME Calls: a usage reader must count calls per
// key, not per instance, or it counts them twice. Denied, Errors,
// RateLimited and the cache counters are per instance. Opaque on purpose:
// the Budget must not be written from outside.
func (e *Evaluator) CallsKey() any { return e.budget }

// Rule reports the rule name this analyzer denies under.
func (e *Evaluator) Rule() string { return e.cfg.Rule }

// FailOpen reports whether a provider failure allows the statement.
func (e *Evaluator) FailOpen() bool { return e.cfg.FailOpen }

// SystemPrompt returns the assembled prompt this Evaluator sends.
//
// Exported for tests and for an operator-facing report: the config file shows
// what was written, not what three levels of precedence resolved to.
func (e *Evaluator) SystemPrompt() string { return e.prompt }
