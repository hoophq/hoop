package services

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/hoophq/hoop/gateway/models"
	"github.com/hoophq/hoop/sidecar/daemon"
	"github.com/hoophq/hoop/sidecar/policy"
	"gorm.io/gorm"
)

// ComposeSidecarConfiguration adds bound rules at handshake without changing
// the stored config. Copy sidecar blocks without translation and change only
// hot-reloadable sections: guardrails, mask, analyzer and rule_library.
func ComposeSidecarConfiguration(db *gorm.DB, sc *models.Sidecar) (daemon.Config, error) {
	return composeSidecarConfiguration(db, sc, "", "", false)
}

// ComposeSidecarConfigurationFrom is the document the handshake serves, over
// bound rules the caller already read: it reads them once, to decide whether
// the document it served last time still stands, and folds them only when it
// does not. Unlike ComposeSidecarConfiguration it leaves out every listener
// not served yet that waits for a required rule (withoutHeldListeners).
func ComposeSidecarConfigurationFrom(sc *models.Sidecar, bound models.SidecarBoundRules) (daemon.Config, error) {
	cfg, err := foldSidecarRules(daemon.Config(sc.Configuration), bound.Guardrails, bound.Masking, bound.Analyzers)
	if err != nil {
		return cfg, err
	}
	return withoutHeldListeners(cfg, sc.RequiredRules, sc.ServedListeners, bound)
}

// ComposeServedSidecarConfiguration is the document the handshake serves
// this sidecar, read from the database: ComposeSidecarConfiguration less the
// listeners withoutHeldListeners holds. ErrSidecarListenersHeld when that is
// every listener.
func ComposeServedSidecarConfiguration(db *gorm.DB, sc *models.Sidecar) (daemon.Config, error) {
	orgID, err := uuid.Parse(sc.OrgID)
	if err != nil {
		return daemon.Config{}, fmt.Errorf("failed parsing the sidecar organization id: %w", err)
	}
	bound, err := models.ListBoundRulesForSidecar(db, orgID, sc.ID)
	if err != nil {
		return daemon.Config{}, fmt.Errorf("%w: failed loading the rules bound to this sidecar: %v", ErrSidecarRulesUnavailable, err)
	}
	cfg, err := ComposeSidecarConfigurationFrom(sc, bound)
	if err != nil {
		return cfg, err
	}
	return composeRuleLibrary(db, orgID, cfg)
}

// withoutDisplacedDefaults drops an UNCHANGED catalog default mask rule from
// a lane that has another mask rule bound. The admin's rule is the lane's
// masking decision, as a lane that already masks gets no default: kept, the
// default would claim the same entity types (the sidecar refuses two rules
// for one type) and count toward the plan's per-sidecar cap. The binding
// stays, so the default serves again when the admin's rule is unbound.
//
// A default an admin edited is theirs: it is composed and validated like any
// rule. An admin who binds an exact catalog copy next to another rule gets
// the fallback behaviour; the binding records no origin to tell them apart.
func withoutDisplacedDefaults(bound []models.BoundRule) []models.BoundRule {
	isDefault := func(b models.BoundRule) bool { return isUnchangedDefaultSpec(b.RuleName, b.Spec) }
	if !slices.ContainsFunc(bound, func(b models.BoundRule) bool { return !isDefault(b) }) {
		return bound
	}
	return slices.DeleteFunc(slices.Clone(bound), isDefault)
}

// ErrSidecarRulesUnavailable marks a composition that could not be ATTEMPTED,
// as opposed to one the rules make impossible.
//
// The two are different answers to an admin and different HTTP statuses. A
// conflicting binding is theirs to fix and reads 422; a junction table that
// would not read is ours and reads 500. Both still refuse, because a write
// gate that passes when it could not run is the failure this whole file
// exists to prevent.
var ErrSidecarRulesUnavailable = errors.New("the rules bound to this sidecar could not be read")

// composeSidecarConfiguration is ComposeSidecarConfiguration with one rule left
// out of the fold.
//
// The exclusion serves the WRITE path. A rule being edited is already in the
// database under its stored name, so composing it and then folding the incoming
// version in on top counts one rule twice -- and the free tier then refuses an
// edit that changes nothing about the count. skipName is the name the bindings
// currently sit under, which a rename makes differ from the new one; empty
// excludes nothing, which is what a read wants.
// candidates are bindings that are not in the database yet -- the write being
// checked. They are folded in with the stored ones rather than on top of an
// already-composed document, because the three features do not fold the same
// way: a second mask rule REPLACES a lane's block and a second analyzer rule
// on one lane is a conflict, so a candidate laid over a composed result would
// under-count the first and never see the second.
func composeSidecarConfiguration(db *gorm.DB, sc *models.Sidecar, skipKind SidecarRuleKind, skipName string, dropDefaults bool, candidates ...models.BoundRule) (daemon.Config, error) {
	cfg := daemon.Config(sc.Configuration)

	orgID, err := uuid.Parse(sc.OrgID)
	if err != nil {
		return cfg, fmt.Errorf("failed parsing the sidecar organization id: %w", err)
	}

	bound, err := models.ListBoundRulesForSidecar(db, orgID, sc.ID)
	if err != nil {
		return cfg, fmt.Errorf("%w: failed loading the rules bound to this sidecar: %v", ErrSidecarRulesUnavailable, err)
	}
	guardrails, masking, analyzers := bound.Guardrails, bound.Masking, bound.Analyzers
	if skipName != "" {
		switch skipKind {
		case SidecarRuleGuardrail:
			guardrails = withoutRule(guardrails, skipName)
		case SidecarRuleMask:
			masking = withoutRule(masking, skipName)
		case SidecarRuleAnalyzer:
			analyzers = withoutRule(analyzers, skipName)
		}
	}
	if dropDefaults {
		masking = slices.DeleteFunc(slices.Clone(masking), func(b models.BoundRule) bool {
			return isUnchangedDefaultSpec(b.RuleName, b.Spec)
		})
	}
	switch {
	case len(candidates) == 0:
	case skipKind == SidecarRuleGuardrail:
		guardrails = append(guardrails, candidates...)
	case skipKind == SidecarRuleMask:
		masking = append(masking, candidates...)
	case skipKind == SidecarRuleAnalyzer:
		analyzers = append(analyzers, candidates...)
	default:
		return cfg, fmt.Errorf("cannot compose a candidate %s rule", skipKind)
	}
	composed, err := foldSidecarRules(cfg, guardrails, masking, analyzers)
	if err != nil {
		return composed, err
	}
	// After the fold: a level's AI rules come from the bound analyzer rule
	// as well as from the stored listener block.
	return composeRuleLibrary(db, orgID, composed)
}

// withoutRule drops every binding of one rule, by the name the bindings are
// stored under.
func withoutRule(bound []models.BoundRule, name string) []models.BoundRule {
	kept := make([]models.BoundRule, 0, len(bound))
	for _, b := range bound {
		if b.RuleName == name {
			continue
		}
		kept = append(kept, b)
	}
	return kept
}

// foldSidecarRules is the composition itself, separated from the loading so
// the invariants the fleet depends on can be tested over values instead of a
// database: that the result still decodes strictly (no key an older sidecar
// would refuse), and that nothing a rule contributes lands outside the
// hot-reloadable sections.
func foldSidecarRules(cfg daemon.Config, guardrails, masking, analyzers []models.BoundRule) (daemon.Config, error) {
	// Copy the listener slice before writing into it. cfg shares its backing
	// array with the row the middleware loaded, and composing in place would
	// leave the next request reading a document with rules already folded in
	// -- which would then be folded again.
	listeners := make([]daemon.ListenerConfig, len(cfg.Listeners))
	copy(listeners, cfg.Listeners)
	cfg.Listeners = listeners

	// listenerIndex resolves a binding to its lane, or reports that the lane is
	// gone. Skipping a missing one would serve a document that silently
	// enforces less than the admin sees bound, so every caller turns it into a
	// refusal the handshake answers with -- and the sidecar keeps the rules it
	// already has rather than losing them.
	listenerIndex := func(kind, ruleName, listenerName string) (int, error) {
		if listenerName == "" {
			return -1, fmt.Errorf("%s rule %q is bound to this sidecar without naming a listener, "+
				"which this version does not distribute; rebind it to the listeners that must "+
				"enforce it", kind, ruleName)
		}
		for i, l := range listeners {
			if l.Name == listenerName {
				return i, nil
			}
		}
		return -1, fmt.Errorf("%s rule %q is bound to listener %q, which this sidecar's "+
			"configuration no longer has; rebind or restore the listener", kind, ruleName, listenerName)
	}

	// Guardrails CONCATENATE. The daemon evaluates first-match-wins among
	// rules that deny, so adding is monotonic in the allow/deny outcome.
	// Appending also preserves `rules: []`, which is how a lane opts out of
	// the defaults entirely.
	for _, b := range guardrails {
		var block daemon.GuardrailsConfig
		if err := decodeSpec(b.Spec, &block); err != nil {
			return cfg, fmt.Errorf("guardrail rule %q: %w", b.RuleName, err)
		}
		if len(block.Rules) == 0 {
			continue
		}
		idx, err := listenerIndex("guardrail", b.RuleName, b.ListenerName)
		if err != nil {
			return cfg, err
		}
		listeners[idx].Guardrails = appendGuardrails(listeners[idx].Guardrails, block.Rules)
	}

	// Masking REPLACES, so every rule bound to one lane is collected and that
	// lane is written once. The asymmetry with guardrails is the daemon's, not
	// a choice here: a mask rule owns an entity type, and two rules rewriting
	// one value is not a policy anyone wrote.
	maskByLane := map[string][]models.BoundRule{}
	lanes := []string{}
	for _, b := range masking {
		if _, seen := maskByLane[b.ListenerName]; !seen {
			lanes = append(lanes, b.ListenerName)
		}
		maskByLane[b.ListenerName] = append(maskByLane[b.ListenerName], b)
	}
	for _, lane := range lanes {
		rules := []json.RawMessage{}
		for _, b := range withoutDisplacedDefaults(maskByLane[lane]) {
			// The rules stay RAW here. Their shape belongs to the detector
			// plugin the sidecar links, which is why daemon.MaskConfig keeps
			// them as bytes too; what this layer owns is which lane they land
			// on. The write gate is where they are checked.
			var block struct {
				Rules []json.RawMessage `json:"rules"`
			}
			if err := decodeSpec(b.Spec, &block); err != nil {
				return cfg, fmt.Errorf("data masking rule %q: %w", b.RuleName, err)
			}
			rules = append(rules, block.Rules...)
		}
		if len(rules) == 0 {
			continue
		}
		idx, err := listenerIndex("data masking", maskByLane[lane][0].RuleName, lane)
		if err != nil {
			return cfg, err
		}
		// The sidecar refuses a column rule in an mcp lane's own block, so
		// it is skipped here, whatever route bound it.
		if isMCPListener(listeners[idx]) {
			rules = slices.DeleteFunc(rules, daemon.MaskRuleNamesColumns)
			if len(rules) == 0 {
				continue
			}
		}
		raw, err := json.Marshal(rules)
		if err != nil {
			return cfg, fmt.Errorf("failed rendering the mask rules for listener %q: %w", lane, err)
		}
		listeners[idx].Mask = &daemon.MaskConfig{Rules: raw}
	}

	// The analyzer is ONE BLOCK per lane, not a list: a lane wanting several
	// analyzers has no block equivalent in the daemon. Two rules bound to one
	// listener is therefore a conflict rather than a merge, and it is refused
	// instead of resolved by whichever row came back last.
	claimed := map[string]string{}
	for _, b := range analyzers {
		if owner, taken := claimed[b.ListenerName]; taken {
			return cfg, fmt.Errorf("analyzer rules %q and %q are both bound to listener %q; a "+
				"listener runs one analyzer block, so bind one rule to it", owner, b.RuleName,
				b.ListenerName)
		}
		claimed[b.ListenerName] = b.RuleName

		idx, err := listenerIndex("analyzer", b.RuleName, b.ListenerName)
		if err != nil {
			return cfg, err
		}
		var block daemon.LaneAnalyzerConfig
		if err := decodeSpec(b.Spec, &block); err != nil {
			return cfg, fmt.Errorf("analyzer rule %q: %w", b.RuleName, err)
		}
		listeners[idx].Analyzer = mergeAnalyzerBlock(listeners[idx].Analyzer, block)
	}
	// With no rule bound, an override-only block does nothing, and the sidecar refuses it.
	for i, l := range listeners {
		if l.Analyzer != nil && claimed[l.Name] == "" && l.Analyzer.OverridesOnly() {
			listeners[i].Analyzer = nil
		}
	}
	return cfg, nil
}

// mergeAnalyzerBlock lays a rule over the listener's own analyzer block.
//
// The rule owns the risk DECISION -- what is classified and what each verdict
// does. The listener keeps the controls a control plane has no business
// setting from a rule form: what leaves the process, what happens when the
// provider is down, and what one classification may cost.
//
// Replacing the whole block instead would silently revert two safety
// properties an operator wrote down. `send: refuse` becomes the inherited
// default, so statement text a relay exists to keep away from a model vendor
// is posted to one; `fail_open: false` becomes the inherited value, true on a
// sidecar section that sets it, so a provider outage starts allowing the
// statements the block was there to deny. Neither failure
// is visible anywhere: the document still validates and the lane still
// reports an analyzer.
//
// A nil base is a lane with no analyzer block of its own. The rule's block is
// then the lane's, and the controls it leaves out inherit the sidecar's
// top-level analyzer section. ValidateSidecarRuleTargets refuses the binding
// when that section is missing.
func mergeAnalyzerBlock(base *daemon.LaneAnalyzerConfig, rule daemon.LaneAnalyzerConfig) *daemon.LaneAnalyzerConfig {
	if base == nil {
		return &rule
	}
	out := *base

	// What the rule form writes, and every one of these REPLACES: a rule
	// naming no trigger classifies everything on purpose, and a level it
	// leaves unset allows on purpose. Falling back to the listener here
	// would make a rule unable to widen what it narrowed.
	out.Trigger = rule.Trigger
	out.HighRisk, out.MediumRisk, out.LowRisk = rule.HighRisk, rule.MediumRisk, rule.LowRisk
	out.Approvers, out.Handoffs, out.AIRules = rule.Approvers, rule.Handoffs, rule.AIRules
	out.Prompt, out.Message = rule.Prompt, rule.Message

	// The overrides, kept from the listener unless the rule names one. The
	// form writes only max_calls today; the rest are here because the spec is
	// stored as the daemon's own type, so a spec that names one means it.
	if rule.MaxCalls != 0 {
		out.MaxCalls = rule.MaxCalls
	}
	if rule.TimeoutSec != 0 {
		out.TimeoutSec = rule.TimeoutSec
	}
	if rule.MaxInputBytes != 0 {
		out.MaxInputBytes = rule.MaxInputBytes
	}
	if rule.Send != "" {
		out.Send = rule.Send
	}
	if rule.FailOpen != nil {
		out.FailOpen = rule.FailOpen
	}
	if rule.Cache != nil {
		out.Cache = rule.Cache
	}
	// Field by field, as the sidecar merges a block over its top-level
	// default: a rule naming only calls keeps the listener's per_sec and
	// burst, where replacing the struct would drop them and serve a rate
	// the sidecar refuses or one with another burst.
	if rule.RateLimit != nil {
		var rate daemon.AnalyzerRateLimitConfig
		if base.RateLimit != nil {
			rate = *base.RateLimit
		}
		if rule.RateLimit.Calls != 0 {
			rate.Calls = rule.RateLimit.Calls
		}
		if rule.RateLimit.PerSec != 0 {
			rate.PerSec = rule.RateLimit.PerSec
		}
		if rule.RateLimit.Burst != 0 {
			rate.Burst = rule.RateLimit.Burst
		}
		out.RateLimit = &rate
	}
	if rule.ApprovalRule != "" {
		out.ApprovalRule = rule.ApprovalRule
	}
	if rule.ReviewMode != "" {
		out.ReviewMode = rule.ReviewMode
	}
	if rule.SpendApprovalOn != "" {
		out.SpendApprovalOn = rule.SpendApprovalOn
	}
	if len(rule.MatchIgnore) > 0 {
		out.MatchIgnore = rule.MatchIgnore
	}
	return &out
}

// decodeSpec reads a stored sidecar_spec into the daemon's own type, strictly.
//
// Strictly, because the column is JSONB and nothing in the database constrains
// its shape: a key the daemon does not declare would reach a sidecar that
// refuses its WHOLE document over it, and the sidecar cannot recover on its
// own. Failing here answers the handshake with an error instead, which a
// sidecar survives by keeping the rules it already has.
func decodeSpec(raw json.RawMessage, into any) error {
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(into); err != nil {
		return fmt.Errorf("its stored sidecar rule is not a shape a sidecar accepts: %w", err)
	}
	// An analyzer spec may use the approval spellings. Folded here, at the one
	// decode every reader shares, so no reader on the plane sees an alias:
	// holds checks, the merge into a lane and the served document all read
	// require_review and review_mode.
	if block, ok := into.(*daemon.LaneAnalyzerConfig); ok {
		if err := block.Canonicalize(); err != nil {
			return fmt.Errorf("its stored sidecar rule is not a shape a sidecar accepts: %w", err)
		}
	}
	return nil
}

// appendGuardrails adds rules to a block, creating it when absent.
func appendGuardrails(gc *daemon.GuardrailsConfig, rules []policy.Rule) *daemon.GuardrailsConfig {
	if gc == nil {
		return &daemon.GuardrailsConfig{Rules: rules}
	}
	out := *gc
	out.Rules = append(append([]policy.Rule{}, gc.Rules...), rules...)
	return &out
}

// ErrSidecarCapabilityMissing marks a document the sidecar's build cannot
// decode. It is the admin's to fix, so it reads 422.
type ErrSidecarCapabilityMissing struct{ Reason string }

func (e ErrSidecarCapabilityMissing) Error() string { return e.Reason }

// CheckSidecarCapabilities refuses a composed document that the sidecar's last
// handshake says it cannot decode, as the handshake serves it
// (daemon.ServeLevelApprovers). A sidecar that never handshaked passes: its
// support is unknown, and the handshake refuses to serve it instead.
func CheckSidecarCapabilities(sc *models.Sidecar, composed daemon.Config) error {
	if sc.Capabilities == nil {
		return nil
	}
	hs := daemon.Handshake{Version: reportedVersion(sc), Capabilities: sc.Capabilities}
	if err := daemon.CheckServable(daemon.ServeLevelApprovers(composed, hs), hs); err != nil {
		return ErrSidecarCapabilityMissing{Reason: fmt.Sprintf("sidecar %q: %v", sc.Name, err)}
	}
	return nil
}

// ErrSidecarAnalyzerInvalid marks a composed analyzer block the sidecar would
// refuse. It is the admin's to fix, so it reads 422.
type ErrSidecarAnalyzerInvalid struct{ Reason string }

func (e ErrSidecarAnalyzerInvalid) Error() string { return e.Reason }

// validateComposedAnalyzers runs the sidecar's own check on every lane's
// analyzer block AS SERVED. A rule and a listener block are each valid alone
// and can compose into one the sidecar refuses, such as review_mode on a lane
// whose bound rule holds nothing; the sidecar then refuses the whole document.
// The lane half runs here too: a listener's own block reaches no other check
// of it, since the plane never runs daemon.Validate.
func validateComposedAnalyzers(cfg daemon.Config) error {
	var problems []string
	for _, l := range cfg.Listeners {
		problems = append(problems, daemon.ValidateLaneAnalyzerBlock(l.Analyzer, l.Name)...)
		problems = append(problems, daemon.ValidateHoldOnLane(l.Analyzer, l, l.Name+": analyzer block")...)
	}
	problems = append(problems, cfg.CheckServedAnalyzer()...)
	problems = append(problems, daemon.ValidateLaneTriggers(cfg)...)
	if len(problems) > 0 {
		return ErrSidecarAnalyzerInvalid{Reason: strings.Join(problems, "; ")}
	}
	return nil
}

// CheckStoredSidecarConfiguration is CheckSidecarConfiguration for a stored
// document, with its bound analyzer rules folded in as they are served. A
// binding to a missing lane is left to the binding check.
func CheckStoredSidecarConfiguration(db *gorm.DB, sc *models.Sidecar) error {
	cfg := daemon.Config(sc.Configuration)
	orgID, err := uuid.Parse(sc.OrgID)
	if err != nil {
		return fmt.Errorf("failed parsing the sidecar organization id: %w", err)
	}
	bound, err := models.ListBoundRulesForSidecar(db, orgID, sc.ID)
	if err != nil {
		return fmt.Errorf("%w: failed loading the rules bound to this sidecar: %v", ErrSidecarRulesUnavailable, err)
	}
	var analyzers []models.BoundRule
	for _, b := range bound.Analyzers {
		if slices.ContainsFunc(cfg.Listeners, func(l daemon.ListenerConfig) bool { return l.Name == b.ListenerName }) {
			analyzers = append(analyzers, b)
		}
	}
	return CheckSidecarConfigurationWithAnalyzers(cfg, analyzers)
}

// CheckSidecarConfigurationWithAnalyzers is CheckSidecarConfiguration for the
// document served with these analyzer rules bound.
func CheckSidecarConfigurationWithAnalyzers(cfg daemon.Config, analyzers []models.BoundRule) error {
	if cfg.LoadFromDisk != nil && *cfg.LoadFromDisk {
		return nil
	}
	bound := map[string]bool{}
	for _, b := range analyzers {
		bound[b.ListenerName] = true
	}
	var problems []string
	for _, l := range cfg.Listeners {
		if l.Analyzer != nil && !bound[l.Name] && l.Analyzer.OverridesOnly() {
			problems = append(problems, daemon.LaneOverrideProblems(l.Analyzer, l.Name)...)
		}
	}
	if len(problems) > 0 {
		return ErrSidecarConfigInvalid{Err: errors.New(problems[0]), Problems: problems}
	}
	cfg, err := foldSidecarRules(cfg, nil, nil, analyzers)
	if err != nil {
		return ErrSidecarBindingBroken{Reason: err.Error()}
	}
	return CheckSidecarConfiguration(cfg)
}

// CheckComposedSidecarConfiguration refuses a configuration write whose served
// document a sidecar could not run: an analyzer block the sidecar refuses, or
// a feature its last handshake did not report. It composes, because a rule
// bound to a lane can be what breaks the block.
func CheckComposedSidecarConfiguration(db *gorm.DB, sc *models.Sidecar) error {
	composed, err := ComposeSidecarConfiguration(db, sc)
	if err != nil {
		if errors.Is(err, ErrSidecarRulesUnavailable) {
			return err
		}
		return ErrSidecarBindingBroken{Reason: err.Error()}
	}
	if err := validateComposedAnalyzers(composed); err != nil {
		return err
	}
	if err := validateComposedMasks(composed); err != nil {
		var problems maskProblems
		errors.As(err, &problems)
		return ErrSidecarBindingBroken{Reason: err.Error(), Problems: problems}
	}
	return CheckSidecarCapabilities(sc, composed)
}

// validateComposedMasks refuses a lane mask the sidecar's masker refuses at
// load, and with it the whole document: two rules for one entity type, or a
// type the pii section's detector does not run (sidecar/pii/alcatraz,
// BuildMasker). The masker is a nested module the plane does not link, so
// this mirrors those two checks, as the masker reads a rule: the deprecated
// `entity` spelling counts, and a column rule needs no detector (its entity
// is a label). The other checks need the detector itself.
func validateComposedMasks(cfg daemon.Config) error {
	var problems []string
	for _, l := range cfg.Listeners {
		block := effectiveMask(cfg.Mask, l.Mask)
		if block == nil || len(block.Rules) == 0 {
			continue
		}
		var rules []struct {
			Name     string   `json:"name"`
			Entity   string   `json:"entity"`
			Entities []string `json:"entities"`
			Columns  []string `json:"columns"`
		}
		if err := json.Unmarshal(block.Rules, &rules); err != nil {
			continue // the shape is the plugin's; other checks own it
		}
		owner := map[string]string{}
		byColumn := map[string]string{}
		for _, r := range rules {
			ents := r.Entities
			if r.Entity != "" {
				if len(ents) > 0 {
					problems = append(problems, fmt.Sprintf(
						"listener %q: mask rule %q sets both entity and entities", l.Name, r.Name))
					continue
				}
				ents = []string{r.Entity}
			}
			if len(r.Columns) > 0 {
				// A column rule runs no detector; its one entity is a label.
				if len(ents) > 1 {
					problems = append(problems, fmt.Sprintf(
						"listener %q: mask rule %q names %d entities beside columns; name one or none", l.Name, r.Name, len(ents)))
				}
				for _, col := range r.Columns {
					key := strings.ToLower(strings.TrimSpace(col))
					if key == "" {
						problems = append(problems, fmt.Sprintf("listener %q: mask rule %q has an empty column name", l.Name, r.Name))
						continue
					}
					if prev, dup := byColumn[key]; dup {
						problems = append(problems, fmt.Sprintf(
							"listener %q: column %q is masked by both %q and %q", l.Name, key, prev, r.Name))
						continue
					}
					byColumn[key] = r.Name
				}
				continue
			}
			spec, err := json.Marshal(map[string]any{"rules": []any{map[string]any{"entities": ents}}})
			if err == nil && !detectorCovers(cfg.PII, spec) {
				problems = append(problems, fmt.Sprintf(
					"listener %q: mask rule %q names an entity type the pii section does not detect", l.Name, r.Name))
			}
			for _, e := range ents {
				if prev, dup := owner[e]; dup {
					problems = append(problems, fmt.Sprintf(
						"listener %q: entity %q is masked by both %q and %q", l.Name, e, prev, r.Name))
					continue
				}
				owner[e] = r.Name
			}
		}
	}
	if len(problems) > 0 {
		return maskProblems(problems)
	}
	return nil
}

// CheckLaneMasksAgainstBound refuses a listener's own mask block that the
// mask rules bound to the listener replace. validateComposedMasks cannot see
// it: composition replaces a listener's own mask block with its bound rules
// (foldSidecarRules), so the block would never reach the sidecar and nothing
// would say so. A rule that masks an entity a bound rule masks is named with
// the entity; the other rules of the block, a column rule too, and an empty
// block (the opt-out) are named as rules that would never run.
//
// An inherited top-level rule still runs on the other listeners, so it is
// refused only for an entity a bound rule masks. A column rule is not
// compared: its entity is a label. The bound rules are the ones the handshake
// serves: an unedited default another bound rule displaces is left out.
func CheckLaneMasksAgainstBound(db *gorm.DB, sc *models.Sidecar) error {
	orgID, err := uuid.Parse(sc.OrgID)
	if err != nil {
		return fmt.Errorf("failed parsing the sidecar organization id: %w", err)
	}
	bound, err := models.ListBoundRulesForSidecar(db, orgID, sc.ID)
	if err != nil {
		return fmt.Errorf("%w: failed loading the rules bound to this sidecar: %v", ErrSidecarRulesUnavailable, err)
	}
	byLane := map[string][]models.BoundRule{}
	for _, b := range bound.Masking {
		byLane[b.ListenerName] = append(byLane[b.ListenerName], b)
	}
	cfg := daemon.Config(sc.Configuration)
	// A top-level block that reaches no listener is one problem, not one for
	// each listener that inherits it.
	top := unreachedTopMask(cfg, bound.Masking)
	var problems []string
	for i, l := range cfg.Listeners {
		rules := byLane[l.Name]
		if len(rules) == 0 {
			continue
		}
		block := effectiveMask(cfg.Mask, l.Mask)
		if block == nil || (top != "" && effectiveMask(nil, l.Mask) == nil) {
			continue
		}
		own := maskRuleEntities(block.Rules)
		named := map[int]bool{}
		for _, b := range withoutDisplacedDefaults(rules) {
			var spec struct {
				Rules json.RawMessage `json:"rules"`
			}
			if err := json.Unmarshal(b.Spec, &spec); err != nil {
				continue // the shape is the plugin's; the write gate of the rule owns it
			}
			for _, theirs := range maskRuleEntities(spec.Rules) {
				for _, mine := range own {
					if shared := sharedEntities(mine.entities, theirs.entities); len(shared) > 0 {
						named[mine.at] = true
						problems = append(problems, fmt.Sprintf(
							"listener %q: mask rule %q masks %s, which the bound rule %q already masks; "+
								"Hoop serves the bound rules in place of this listener's own, so remove %s here "+
								"or unbind %q", l.Name, mine.name, strings.Join(shared, ", "), b.RuleName,
							pluralThem(len(shared)), b.RuleName))
					}
				}
			}
		}
		if p := displacedLaneMask(cfg, i, rules, named); p != "" {
			problems = append(problems, p)
		}
	}
	if top != "" {
		problems = append(problems, top)
	}
	if len(problems) > 0 {
		return ErrSidecarBindingBroken{Reason: strings.Join(problems, "; "), Problems: problems}
	}
	return nil
}

// displacedLaneMask is the problem of listener i's own mask block when its
// bound rules replace it, or empty. named are the positions in the block of
// the rules already refused for an entity. The fold is composition's own, so a block it keeps
// (an mcp lane whose bound rules are all column rules) is not refused.
func displacedLaneMask(cfg daemon.Config, i int, rules []models.BoundRule, named map[int]bool) string {
	l := cfg.Listeners[i]
	own := effectiveMask(nil, l.Mask)
	if own == nil {
		return ""
	}
	folded, err := foldSidecarRules(cfg, nil, rules, nil)
	if err != nil {
		// A stored rule this build cannot read: CheckComposedSidecarConfiguration
		// refuses the write for it, with that reason.
		return ""
	}
	// The fold writes a new block when it replaces the listener's own, and
	// keeps the pointer when the bound rules add nothing.
	if folded.Listeners[i].Mask == l.Mask {
		return ""
	}
	boundNames := boundRuleNamesByLane(nil, rules)[l.Name]
	theBound := "the bound rule " + quotedNames(boundNames)
	if len(boundNames) > 1 {
		theBound = "the bound rules " + quotedNames(boundNames)
	}
	var entries []struct {
		Name string `json:"name"`
	}
	_ = json.Unmarshal(own.Rules, &entries) // the sidecar's validation owns the shape
	if len(entries) == 0 {
		// `rules: []`, or the deprecated `enabled: false` (effectiveMask).
		return fmt.Sprintf("listener %q: its mask block turns masking off, but Hoop serves %s in place of "+
			"this listener's own mask rules, so masking stays on; remove the mask block here or unbind %s",
			l.Name, theBound, quotedNames(boundNames))
	}
	var left []string
	for n, e := range entries {
		if !named[n] {
			left = append(left, maskRuleName(e.Name, n))
		}
	}
	if len(left) == 0 {
		return ""
	}
	rule := "mask rule"
	if len(left) > 1 {
		rule = "mask rules"
	}
	return fmt.Sprintf("listener %q: %s %s would never run, because Hoop serves %s in place of this listener's "+
		"own mask rules; remove %s here or unbind %s", l.Name, rule, quotedNames(left), theBound,
		pluralThem(len(left)), quotedNames(boundNames))
}

// unreachedTopMask is the problem of a top-level mask block that reaches no
// listener because the rules bound to the listeners that would inherit it
// replace it, or empty. A block that each listener replaces with its own
// block is the sidecar's inheritance, written in the text: it is left alone.
func unreachedTopMask(cfg daemon.Config, masking []models.BoundRule) string {
	if effectiveMask(cfg.Mask, nil) == nil || len(cfg.Listeners) == 0 {
		return ""
	}
	folded, err := foldSidecarRules(cfg, nil, masking, nil)
	if err != nil {
		return "" // CheckComposedSidecarConfiguration refuses the write for it
	}
	var replaced []string
	for i, l := range cfg.Listeners {
		if effectiveMask(nil, l.Mask) != nil {
			continue // its own block, in the text
		}
		// The fold keeps the pointer of a listener with no bound mask rule.
		if folded.Listeners[i].Mask == l.Mask {
			return ""
		}
		replaced = append(replaced, l.Name)
	}
	if len(replaced) == 0 {
		return ""
	}
	listeners := "listener " + quotedNames(replaced)
	if len(replaced) > 1 {
		listeners = "listeners " + quotedNames(replaced)
	}
	others := ""
	if len(replaced) < len(cfg.Listeners) {
		others = ", and the other listeners have their own mask blocks"
	}
	// Backquoted, so the editor cannot read the problem as a listener's: it
	// places a problem that starts with a listener's name on that listener.
	return fmt.Sprintf("`mask` at the top level applies to no listener: Hoop serves the rules bound to %s in "+
		"place of it%s; remove the top-level block or unbind those rules", listeners, others)
}

// CheckComposedSidecarLimits refuses a stored document that fits the plan's
// rule caps on its own but not with the rules bound to it. The handshake
// counts the composed document, so such a document stores and is then
// refused at every check-in, and a sidecar that restarts opens no listener.
//
// The count and the caps stay the sidecar's (CheckSidecarConfigurationLimits).
// This only names the bound rules that took the room: one problem for each
// listener a bound rule of the kind over its cap sits on, so the YAML editor
// places it on that listener's line.
func CheckComposedSidecarLimits(db *gorm.DB, sc *models.Sidecar, licenseData json.RawMessage) error {
	composed, err := ComposeSidecarConfiguration(db, sc)
	if err != nil {
		return err
	}
	var overCap ErrSidecarConfigOverCap
	if err := CheckSidecarConfigurationLimits(composed, licenseData); !errors.As(err, &overCap) {
		return err
	}
	orgID, err := uuid.Parse(sc.OrgID)
	if err != nil {
		return fmt.Errorf("failed parsing the sidecar organization id: %w", err)
	}
	bound, err := models.ListBoundRulesForSidecar(db, orgID, sc.ID)
	if err != nil {
		return fmt.Errorf("%w: failed loading the rules bound to this sidecar: %v", ErrSidecarRulesUnavailable, err)
	}
	cfg := daemon.Config(sc.Configuration)
	var problems []string
	for _, k := range []struct {
		kind                string
		guardrails, masking []models.BoundRule
	}{
		{kind: "guardrail", guardrails: bound.Guardrails},
		{kind: "data masking", masking: bound.Masking},
	} {
		folded, err := foldSidecarRules(cfg, k.guardrails, k.masking, nil)
		if err != nil {
			return err
		}
		if CheckSidecarConfigurationLimits(folded, licenseData) == nil {
			continue
		}
		byLane := boundRuleNamesByLane(k.guardrails, k.masking)
		for _, l := range cfg.Listeners {
			names := byLane[l.Name]
			if len(names) == 0 {
				continue
			}
			rule := "rule"
			if len(names) > 1 {
				rule = "rules"
			}
			problems = append(problems, fmt.Sprintf(
				"listener %q: Hoop adds the %s %s %s bound to this listener, and with %s this sidecar "+
					"runs more %s rules than the plan allows. Unbind %s from this listener, or remove a %s "+
					"rule from the text", l.Name, k.kind, rule, quotedNames(names), pluralThem(len(names)),
				k.kind, quotedNames(names), k.kind))
		}
	}
	if len(problems) == 0 {
		return overCap
	}
	return ErrSidecarBindingBroken{Reason: strings.Join(problems, "; "), Problems: problems}
}

// boundRuleNamesByLane names, by listener, the bound rules that add a rule the
// plan counts to the served document: a guardrail block with a rule other
// than ai_analysis (the sidecar does not count those), and a lane's mask
// rules as composition keeps them (withoutDisplacedDefaults).
func boundRuleNamesByLane(guardrails, masking []models.BoundRule) map[string][]string {
	addsRules := func(spec json.RawMessage) bool {
		var block struct {
			Rules []json.RawMessage `json:"rules"`
		}
		return json.Unmarshal(spec, &block) == nil && len(block.Rules) > 0
	}
	byLane := map[string][]string{}
	for _, b := range guardrails {
		var block daemon.GuardrailsConfig
		if json.Unmarshal(b.Spec, &block) != nil {
			continue
		}
		if slices.ContainsFunc(block.Rules, func(r policy.Rule) bool { return r.Type != policy.MatchAIAnalysis }) {
			byLane[b.ListenerName] = append(byLane[b.ListenerName], b.RuleName)
		}
	}
	maskByLane := map[string][]models.BoundRule{}
	for _, b := range masking {
		maskByLane[b.ListenerName] = append(maskByLane[b.ListenerName], b)
	}
	for lane, rules := range maskByLane {
		for _, b := range withoutDisplacedDefaults(rules) {
			if addsRules(b.Spec) {
				byLane[lane] = append(byLane[lane], b.RuleName)
			}
		}
	}
	return byLane
}

// quotedNames renders rule names as a message lists them: "a", "b" and "c".
func quotedNames(names []string) string {
	quoted := make([]string, len(names))
	for i, n := range names {
		quoted[i] = fmt.Sprintf("%q", n)
	}
	if len(quoted) == 1 {
		return quoted[0]
	}
	return strings.Join(quoted[:len(quoted)-1], ", ") + " and " + quoted[len(quoted)-1]
}

// laneMaskRule is one mask rule's name and the entity types it detects.
type laneMaskRule struct {
	name     string
	entities []string
	// at is the rule's position in its block: two rules can show one name.
	at int
}

// maskRuleEntities reads the detector rules of a mask block, as the masker
// reads them: the deprecated `entity` spelling counts, and a column rule is
// left out. A block this build cannot read yields none.
func maskRuleEntities(raw json.RawMessage) []laneMaskRule {
	var rules []struct {
		Name     string   `json:"name"`
		Entity   string   `json:"entity"`
		Entities []string `json:"entities"`
		Columns  []string `json:"columns"`
	}
	if len(raw) == 0 || json.Unmarshal(raw, &rules) != nil {
		return nil
	}
	out := make([]laneMaskRule, 0, len(rules))
	for i, r := range rules {
		if len(r.Columns) > 0 {
			continue
		}
		ents := r.Entities
		if r.Entity != "" {
			ents = append([]string{r.Entity}, ents...)
		}
		if len(ents) > 0 {
			out = append(out, laneMaskRule{name: maskRuleName(r.Name, i), entities: ents, at: i})
		}
	}
	return out
}

// maskRuleName is how a problem names the rule at index i of a mask block:
// its name, or its position when it has none. "(no name)" tells it from a
// rule an admin named "#1".
func maskRuleName(name string, i int) string {
	if name == "" {
		return fmt.Sprintf("#%d (no name)", i+1)
	}
	return name
}

// sharedEntities lists the entities of a that b also names, in a's order.
func sharedEntities(a, b []string) []string {
	var out []string
	for _, e := range a {
		if slices.Contains(b, e) && !slices.Contains(out, e) {
			out = append(out, e)
		}
	}
	return out
}

func pluralThem(n int) string {
	if n == 1 {
		return "it"
	}
	return "them"
}

// maskProblems is validateComposedMasks's refusal: one problem per rule, each
// starting with its listener, joined as one message.
type maskProblems []string

func (p maskProblems) Error() string { return strings.Join(p, "; ") }

// effectiveMask is the block a lane runs, as the daemon resolves it: the
// lane's own when it sets `rules` (an explicit `enabled: false` is `rules:
// []`), else the top-level one, read the same way.
func effectiveMask(top, lane *daemon.MaskConfig) *daemon.MaskConfig {
	read := func(m *daemon.MaskConfig) *daemon.MaskConfig {
		if m == nil {
			return nil
		}
		if m.Enabled != nil && !*m.Enabled {
			return &daemon.MaskConfig{Rules: json.RawMessage("[]")}
		}
		if m.Rules == nil {
			return nil
		}
		return m
	}
	if b := read(lane); b != nil {
		return b
	}
	return read(top)
}

// reportedVersion is the release the sidecar last reported, or empty.
func reportedVersion(sc *models.Sidecar) string {
	if sc.ReportedVersion == nil {
		return ""
	}
	return *sc.ReportedVersion
}
