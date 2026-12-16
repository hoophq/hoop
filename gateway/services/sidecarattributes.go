package services

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"

	"github.com/hoophq/hoop/gateway/models"
	"github.com/hoophq/hoop/sidecar/daemon"
)

// Why a sidecar does not run a rule one of its attributes reaches. The web
// app shows each one beside the rule, so an admin sees what the sidecar
// enforces and what only an agent does.
const (
	// The rule has no sidecar half: a gateway agent runs it, a sidecar cannot.
	AttributeRuleAgentOnly = "agent_only"
	// The sidecar runs its own config file, which owns its rules.
	AttributeRuleConfigFile = "config_file"
	// A catalog template written for other protocols than this listener's.
	AttributeRuleNotForProtocol = "not_for_protocol"
	// The sidecar's own checks refuse the rule on this listener.
	AttributeRuleRefused = "refused_on_listener"
	// The listener already runs another analyzer rule; it runs one.
	AttributeRuleAnalyzerConflict = "analyzer_conflict"
	// Adding it would put the sidecar over its license's rule cap.
	AttributeRuleOverPlanLimit = "over_plan_limit"
	// The listener masks by its config. A served mask block replaces that
	// set, so a rule an attribute reaches would remove what it masks.
	AttributeRuleMaskInConfig = "mask_in_config"
	// The sidecar's build cannot read what the rule needs; a newer one can.
	AttributeRuleNeedsUpgrade = "needs_upgrade"
	// The sidecar's configuration names no AI model to classify with.
	AttributeRuleNoAIModel = "no_ai_model"
	// Another mask rule on the listener masks an entity or column this one
	// names. The sidecar refuses two rules for one, so the first one wins.
	AttributeRuleMaskOverlap = "mask_overlap"
)

// AttributeRuleSkip is one listener that does not run a rule, and why.
type AttributeRuleSkip struct {
	Listener string
	Reason   string
}

// AttributeRuleOutcome is what one sidecar does with one rule an attribute
// reaches: the listeners that run it, and those that do not.
type AttributeRuleOutcome struct {
	Kind          string
	RuleName      string
	AttributeName string
	Listeners     []string
	Skipped       []AttributeRuleSkip
}

// ResolveSidecarAttributeRules adds to the rules bound to a sidecar by hand
// the rules its listeners reach through attributes, each where the sidecar
// can run it, and reports per rule where it runs and where it does not.
//
// A rule is skipped, never an error. An attribute is set for a whole fleet
// (a Compliance Pack tags every sidecar), so one rule a listener cannot run
// must not stop the sidecar from getting the rest: an error here would fail
// the handshake, and the sidecar would keep its old rules. The rules bound by
// hand and the protocol defaults are placed first and win a cap.
//
// hs is the build the document is for: a rule that needs a capability the
// build lacks is skipped, so an older sidecar still gets the rest. When the
// rules bound by hand already need one, no rule is skipped for it: the
// handshake refuses that document and names the upgrade, as it did before.
func ResolveSidecarAttributeRules(sc *models.Sidecar, hand models.SidecarBoundRules, rows []models.SidecarAttributeRuleRow, licenseData json.RawMessage, hs daemon.Handshake) (models.SidecarBoundRules, []AttributeRuleOutcome) {
	cfg := daemon.Config(sc.Configuration)
	fileMode := cfg.LoadFromDisk != nil && *cfg.LoadFromDisk
	lanes := map[string]daemon.ListenerConfig{}
	for _, l := range cfg.Listeners {
		lanes[l.Name] = l
	}

	merged := models.SidecarBoundRules{
		Guardrails: slices.Clone(hand.Guardrails),
		Masking:    slices.Clone(hand.Masking),
		Analyzers:  slices.Clone(hand.Analyzers),
	}
	placed := map[string]bool{}
	analyzerOn := map[string]bool{}
	maskOn := map[string]bool{}
	for kind, list := range map[string][]models.BoundRule{
		"guardrail": hand.Guardrails, "datamasking": hand.Masking, "analyzer": hand.Analyzers,
	} {
		for _, b := range list {
			placed[kind+"/"+b.RuleName+"/"+b.ListenerName] = true
			if kind == "analyzer" {
				analyzerOn[b.ListenerName] = true
			}
			if kind == "datamasking" {
				maskOn[b.ListenerName] = true
			}
		}
	}

	servable := func(cfg daemon.Config) bool {
		return daemon.CheckServable(daemon.ServeLevelApprovers(cfg, hs), hs) == nil
	}
	baseServable := false
	if base, err := foldSidecarRules(cfg, merged.Guardrails, merged.Masking, merged.Analyzers); err == nil {
		baseServable = servable(base)
	}

	var outcomes []AttributeRuleOutcome
	index := map[string]int{}
	outcome := func(r models.SidecarAttributeRuleRow) *AttributeRuleOutcome {
		key := r.Kind + "/" + r.RuleName + "/" + r.AttributeName
		if i, ok := index[key]; ok {
			return &outcomes[i]
		}
		index[key] = len(outcomes)
		outcomes = append(outcomes, AttributeRuleOutcome{
			Kind: r.Kind, RuleName: r.RuleName, AttributeName: r.AttributeName,
			Listeners: []string{}, Skipped: []AttributeRuleSkip{},
		})
		return &outcomes[len(outcomes)-1]
	}

	for _, r := range rows {
		o := outcome(r)
		skip := func(reason string) {
			o.Skipped = append(o.Skipped, AttributeRuleSkip{Listener: r.ListenerName, Reason: reason})
		}
		lane, inLanes := lanes[r.ListenerName]
		// A template for another protocol says so first, agent-only or not:
		// a Redis rule on an HTTP listener is not a gap in the sidecar.
		if r.Kind == "guardrail" && inLanes {
			if tpl, ok := guardrailTemplate(r.RuleName); ok && !slices.Contains(tpl.Protocols, lane.Protocol) {
				skip(AttributeRuleNotForProtocol)
				continue
			}
		}
		kind, ok := sidecarRuleKinds[r.Kind]
		switch {
		case !ok || len(r.Spec) == 0 || string(r.Spec) == "null":
			skip(AttributeRuleAgentOnly)
			continue
		case fileMode:
			skip(AttributeRuleConfigFile)
			continue
		}
		if !inLanes {
			continue // a mirror of a listener this write removed
		}
		key := r.Kind + "/" + r.RuleName + "/" + r.ListenerName
		if placed[key] {
			o.Listeners = appendOnce(o.Listeners, r.ListenerName)
			continue
		}
		if kind == SidecarRuleAnalyzer && cfg.Analyzer == nil && lane.Analyzer == nil {
			skip(AttributeRuleNoAIModel)
			continue
		}
		if ValidateSidecarRuleSpec(kind, r.RuleName, r.Spec) != nil ||
			validateSpecForLane(kind, r.RuleName, r.Spec, sc.Name, lane, cfg.Analyzer != nil) != nil {
			skip(AttributeRuleRefused)
			continue
		}
		if kind == SidecarRuleAnalyzer && (analyzerOn[r.ListenerName] || lane.Analyzer != nil) {
			skip(AttributeRuleAnalyzerConflict)
			continue
		}

		if kind == SidecarRuleMask && !maskOn[r.ListenerName] && (lane.Mask != nil || cfg.Mask != nil) {
			skip(AttributeRuleMaskInConfig)
			continue
		}

		if kind == SidecarRuleMask && maskOverlaps(merged.Masking, r.ListenerName, r.Spec) {
			skip(AttributeRuleMaskOverlap)
			continue
		}

		b := models.BoundRule{RuleName: r.RuleName, ListenerName: r.ListenerName, Spec: r.Spec}
		trial := merged
		switch kind {
		case SidecarRuleGuardrail:
			trial.Guardrails = append(slices.Clone(merged.Guardrails), b)
		case SidecarRuleMask:
			trial.Masking = append(slices.Clone(merged.Masking), b)
		case SidecarRuleAnalyzer:
			trial.Analyzers = append(slices.Clone(merged.Analyzers), b)
		}
		composed, err := foldSidecarRules(cfg, trial.Guardrails, trial.Masking, trial.Analyzers)
		if err != nil {
			skip(AttributeRuleRefused)
			continue
		}
		if baseServable && !servable(composed) {
			skip(AttributeRuleNeedsUpgrade)
			continue
		}
		if err := CheckSidecarConfigurationLimits(composed, licenseData); err != nil {
			var overCap ErrSidecarConfigOverCap
			if errors.As(err, &overCap) {
				skip(AttributeRuleOverPlanLimit)
			} else {
				skip(AttributeRuleRefused)
			}
			continue
		}
		merged = trial
		placed[key] = true
		if kind == SidecarRuleAnalyzer {
			analyzerOn[r.ListenerName] = true
		}
		if kind == SidecarRuleMask {
			maskOn[r.ListenerName] = true
		}
		o.Listeners = appendOnce(o.Listeners, r.ListenerName)
	}
	return merged, outcomes
}

// maskOverlaps reports whether spec names an entity or a column that a mask
// rule already bound to the listener names. The sidecar's masker refuses a
// set where two rules claim one, and a refused set masks nothing.
func maskOverlaps(bound []models.BoundRule, listener string, spec json.RawMessage) bool {
	claims := func(raw json.RawMessage) []string {
		var block struct {
			Rules []struct {
				Entity   string   `json:"entity"`
				Entities []string `json:"entities"`
				Columns  []string `json:"columns"`
			} `json:"rules"`
		}
		if json.Unmarshal(raw, &block) != nil {
			return nil
		}
		var out []string
		for _, r := range block.Rules {
			if len(r.Columns) > 0 {
				for _, c := range r.Columns {
					out = append(out, "c/"+strings.ToLower(strings.TrimSpace(c)))
				}
				continue
			}
			for _, e := range append(r.Entities, r.Entity) {
				if e != "" {
					out = append(out, "e/"+e)
				}
			}
		}
		return out
	}
	taken := map[string]bool{}
	for _, b := range bound {
		if b.ListenerName == listener {
			for _, c := range claims(b.Spec) {
				taken[c] = true
			}
		}
	}
	for _, c := range claims(spec) {
		if taken[c] {
			return true
		}
	}
	return false
}

// sidecarRuleKinds maps the kind a rule row carries to the binding kind. An
// access request rule has no sidecar half.
var sidecarRuleKinds = map[string]SidecarRuleKind{
	"guardrail":   SidecarRuleGuardrail,
	"datamasking": SidecarRuleMask,
	"analyzer":    SidecarRuleAnalyzer,
}

func appendOnce(list []string, v string) []string {
	if slices.Contains(list, v) {
		return list
	}
	return append(list, v)
}
