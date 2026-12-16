// What a sidecar does with the rules of one attribute (`attribute_rules`):
// rules that run on a listener, rules for protocols no listener runs, rules
// only gateway connections run, and rules the sidecar skips for another
// reason (plan limit, AI model, listener).
// Null when the rules were not resolved: unknown is not zero.
export function packRuleCounts(attributeRules, attribute) {
  if (!Array.isArray(attributeRules)) return null
  const counts = { runs: 0, otherProtocol: 0, gatewayOnly: 0, skipped: 0 }
  for (const rule of attributeRules ?? []) {
    if (rule.attribute_name !== attribute) continue
    if (rule.listeners.length > 0) counts.runs += 1
    else if (rule.skipped.length > 0 && rule.skipped.every((s) => s.reason === 'not_for_protocol'))
      counts.otherProtocol += 1
    else if (rule.skipped.some((s) => s.reason === 'agent_only')) counts.gatewayOnly += 1
    else counts.skipped += 1
  }
  return counts
}

// Whether the sidecar's attributes were read. A record without them (a list
// answer, or a failed read) must not be saved from: the save replaces the
// whole set, and an empty one would remove every attribute.
export function attributesKnown(sidecar) {
  return Array.isArray(sidecar?.attributes) && !sidecar.attributes_unavailable
}
