package daemon

import (
	"fmt"

	"github.com/hoophq/hoop/sidecar/policy"
)

// This file is ENG-1239: a resource pattern no request on the lane can reach
// as the author meant it. A config file, -validate and the control plane's
// save and bind refuse one. A document the control plane SERVED does not:
// the plane checks on write, so it can serve a document stored before that
// check, and one shared lane would then stop the whole fleet at boot. A
// served document runs every pattern as the release before the check did,
// and the lane warns about each one (servedPatternNotes). Nothing is
// dropped: the check also refuses a pattern that matches a request whose
// path holds that literal text, such as /api/v1*/users, and a rule the old
// release enforced must keep enforcing. A rule_library rule is never
// dropped either (buildLaneAIRules).

// laneRuleReach is what a rule's resources are compared with on lc. A grpc or
// spanner lane keeps the method path as the client sent it: never
// normalized, so "*" inside a segment is no wildcard and "*.ext" matches only
// a path that holds that literal text, and never resolved.
func laneRuleReach(lc ListenerConfig) policy.PatternReach {
	if isGRPCTransport(lc) {
		return policy.ReachUnresolved
	}
	return policy.RuleReach
}

// laneScopeReach is what a trigger or match_ignore resource is checked with
// on lc. An http lane compares them with the resolved resource only. A grpc
// or spanner lane compares them with the method path as sent, where "*.ext"
// and a dot segment match only a path that holds that literal text; they
// are refused at authoring, as a literal "*" beside text is on an http lane.
func laneScopeReach(lc ListenerConfig) policy.PatternReach {
	if isGRPCTransport(lc) {
		return 0
	}
	return policy.ReachNormalized
}

// sitePattern is one resource pattern and where the config holds it.
type sitePattern struct{ at, pattern string }

// triggerPatterns lists every resource pattern of t, flat and per item.
func triggerPatterns(t *policy.AITrigger, where string) []sitePattern {
	if t == nil {
		return nil
	}
	var out []sitePattern
	for _, p := range t.Resources {
		out = append(out, sitePattern{where + ": trigger.resources", p})
	}
	for _, list := range [...]struct {
		name  string
		items []policy.AITriggerItem
	}{{"any", t.Any}, {"exclude", t.Exclude}} {
		for i, item := range list.items {
			for _, p := range item.Resources {
				out = append(out, sitePattern{fmt.Sprintf("%s: trigger.%s[%d].resources", where, list.name, i), p})
			}
		}
	}
	return out
}

// scopePatterns lists the trigger and match_ignore patterns of an analyzer
// block.
func scopePatterns(la *LaneAnalyzerConfig, where string) []sitePattern {
	if la == nil {
		return nil
	}
	out := triggerPatterns(la.Trigger, where)
	for i, m := range la.MatchIgnore {
		for j, p := range m.Resources {
			out = append(out, sitePattern{fmt.Sprintf("%s: match_ignore[%d] resources[%d]", where, i, j), p})
		}
	}
	return out
}

// patternProblems refuses each pattern reach cannot hold. The message is the
// one http.sql.fields gives.
func patternProblems(patterns []sitePattern, reach policy.PatternReach) []string {
	var problems []string
	for _, sp := range patterns {
		if err := policy.ValidRulePattern(sp.pattern, reach); err != nil {
			problems = append(problems, fmt.Sprintf(
				"%s %q matches no request as written: %v", sp.at, sp.pattern, err))
		}
	}
	return problems
}

// triggerPatternProblems refuses a trigger resource no request can reach. A
// trigger reads the resolved resource only, so a dot segment is refused: the
// statement it names is never classified, or never excluded.
func triggerPatternProblems(t *policy.AITrigger, reach policy.PatternReach, where string) []string {
	return patternProblems(triggerPatterns(t, where), reach)
}

// scopePatternProblems refuses a trigger or match_ignore resource of an
// analyzer block that no request on lc can reach.
func scopePatternProblems(la *LaneAnalyzerConfig, lc ListenerConfig, where string) []string {
	return patternProblems(scopePatterns(la, where), laneScopeReach(lc))
}

// laneOnlyProblems refuses each of patterns that an http lane's scope check
// accepts and lc's refuses: "*.ext" on a grpc or spanner lane. That form
// comes from the HTTP codec's normalizer, and these lanes keep the method
// path as the client sent it, so /*.Alpha/Upload never matches
// /repro.v1.Alpha/Upload. A pattern every lane refuses is left to
// ValidateLaneAnalyzerBlock, so it is not said twice.
func laneOnlyProblems(patterns []sitePattern, lc ListenerConfig) []string {
	if !isGRPCTransport(lc) {
		return nil
	}
	var added []sitePattern
	for _, sp := range patterns {
		if policy.ValidRulePattern(sp.pattern, policy.ReachNormalized) == nil {
			added = append(added, sp)
		}
	}
	return patternProblems(added, laneScopeReach(lc))
}

// validateScopeOnLane is laneOnlyProblems over an analyzer block's triggers
// and match_ignore: with ValidateLaneAnalyzerBlock, the plane then refuses
// what scopePatternProblems refuses in a config file.
func validateScopeOnLane(la *LaneAnalyzerConfig, lc ListenerConfig, where string) []string {
	return laneOnlyProblems(scopePatterns(la, where), lc)
}

// validateTriggerOnLane is laneOnlyProblems over an ai_analysis rule's
// trigger.
func validateTriggerOnLane(t *policy.AITrigger, lc ListenerConfig, where string) []string {
	return laneOnlyProblems(triggerPatterns(t, where), lc)
}

// ValidateRuleResourcesOnLane refuses a rule resource pattern that
// policy.ValidateRules accepts and lc cannot reach. ValidateRules does not
// know the lane, so it accepts "*.ext", which only the HTTP codec writes. A
// grpc or spanner lane keeps the method path as the client sent it, so a
// rule naming /*.Alpha/Upload there loads and never denies
// /repro.v1.Alpha/Upload. A pattern ValidateRules refuses is left to it.
//
// Exported for the control plane, which knows the lane only once a rule is
// bound to it.
func ValidateRuleResourcesOnLane(rules []policy.Rule, lc ListenerConfig) []string {
	reach := laneRuleReach(lc)
	if reach == policy.RuleReach {
		return nil
	}
	var problems []string
	for _, r := range rules {
		if r.ValidateResources(policy.RuleReach) != nil {
			continue
		}
		if err := r.ValidateResources(reach); err != nil {
			problems = append(problems, err.Error())
		}
	}
	return problems
}

// servedRuleFormat is the note about a resource of a served document's rule
// that a config file refuses. The document compiles it anyway.
const servedRuleFormat = "guardrail rule %q: resource %q is refused in a config file (%v)" + servedSuffix

// libraryRuleFormat is the note about a resource of a rule_library rule
// that the lane's check refuses in a guardrail written for it. The library
// rule keeps it on every lane.
const libraryRuleFormat = "rule_library guardrail %q: resource %q is refused in a guardrail written " +
	"for this lane (%v); the library rule keeps it, as before"

// servedSuffix ends a note about a pattern a served document keeps.
const servedSuffix = "; it runs as before because the control plane served it"

// ruleResourceNotes formats a note, with format, about each resource of
// rules that the lane's check refuses. format takes the rule name, the
// pattern and the reason.
func ruleResourceNotes(rules []policy.Rule, lc ListenerConfig, format string) []string {
	reach := laneRuleReach(lc)
	var notes []string
	for _, r := range rules {
		if r.ValidateResources(reach) == nil {
			continue
		}
		for _, p := range r.Resources {
			if err := policy.ValidRulePattern(p, reach); err != nil {
				notes = append(notes, fmt.Sprintf(format, r.Name, p, err))
			}
		}
	}
	return notes
}

// servedScopeNotes warns about each trigger and match_ignore resource of the
// lane that the lane's check refuses in a config file. A trigger or
// match_ignore pattern is read only at match time, so a served document
// loads it as before.
func servedScopeNotes(lc ListenerConfig, aiRules []policy.Rule) []string {
	patterns := scopePatterns(lc.Analyzer, "analyzer block")
	for _, r := range aiRules {
		patterns = append(patterns, triggerPatterns(r.Trigger, fmt.Sprintf("ai_analysis rule %q", r.Name))...)
	}
	var notes []string
	for _, sp := range patterns {
		if err := policy.ValidRulePattern(sp.pattern, laneScopeReach(lc)); err != nil {
			notes = append(notes, fmt.Sprintf("%s %q is refused in a config file (%v)%s",
				sp.at, sp.pattern, err, servedSuffix))
		}
	}
	return notes
}

// servedPatternNotes is the rule and scope notes for a lane's resolved rules
// and its analyzer block. Empty for a config file, whose validation refused
// every such pattern.
func servedPatternNotes(lc ListenerConfig, rules []policy.Rule) []string {
	_, aiRules := splitAnalyzerRules(rules)
	return append(ruleResourceNotes(rules, lc, servedRuleFormat), servedScopeNotes(lc, aiRules)...)
}
