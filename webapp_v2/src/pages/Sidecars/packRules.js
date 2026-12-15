// What a sidecar does with the rules of one attribute (`attribute_rules`):
// rules that run on a listener, rules only a gateway agent runs, and rules
// the sidecar skips for another reason (protocol, plan limit, listener).
export function packRuleCounts(attributeRules, attribute) {
  const counts = { runs: 0, agentOnly: 0, skipped: 0 }
  for (const rule of attributeRules ?? []) {
    if (rule.attribute_name !== attribute) continue
    if (rule.listeners.length > 0) counts.runs += 1
    else if (rule.skipped.some((s) => s.reason === 'agent_only')) counts.agentOnly += 1
    else counts.skipped += 1
  }
  return counts
}
