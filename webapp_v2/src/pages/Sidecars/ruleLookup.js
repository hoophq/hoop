// The guardrail and masking lists, by rule name. A list whose last read
// failed counts as empty: what the store still holds may be out of date, and
// the page says the list failed.
export function rulesLookup(guardrails, masks, failed = {}) {
  const byName = (list, kind) => new Map((failed[kind] ? [] : (list ?? [])).map((rule) => [rule.name, rule]))
  return { guardrail: byName(guardrails, 'guardrail'), datamasking: byName(masks, 'datamasking') }
}

// The kinds whose list failed and that have a bound rule to link to, as the
// alert names them. Empty when no link is missing.
export function missingLinks(failed, bound) {
  return ['guardrail', 'datamasking'].filter((kind) => failed[kind] && bound.some((b) => b.kind === kind))
}

// Names the guardrail and masking rules bound to the sidecar. It changes
// when a save binds a rule, which can be one the save created (a default):
// the lists are read again then, so the new rule has its Edit link.
export function boundRulesKey(bound) {
  return bound
    .filter((b) => b.kind === 'guardrail' || b.kind === 'datamasking')
    .map((b) => `${b.kind}/${b.rule_name}`)
    .sort()
    .join('\n')
}
