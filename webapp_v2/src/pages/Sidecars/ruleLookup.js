// The guardrail and masking lists, by rule name.
export function rulesLookup(guardrails, masks) {
  const byName = (list) => new Map((list ?? []).map((rule) => [rule.name, rule]))
  return { guardrail: byName(guardrails), datamasking: byName(masks) }
}

// The kinds whose list failed and that have a bound rule to link to, as the
// alert names them. Empty when no link is missing.
export function missingLinks(failed, bound) {
  return ['guardrail', 'datamasking'].filter((kind) => failed[kind] && bound.some((b) => b.kind === kind))
}
