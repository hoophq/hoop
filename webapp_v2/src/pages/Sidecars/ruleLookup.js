// The answers of the guardrail and masking lists, by rule name. `failed`
// names each list that could not be read: its rules then have no Edit link.
export function rulesLookup([guardrails, masks]) {
  const byName = (r) => new Map((r.status === 'fulfilled' ? (r.value.data ?? []) : []).map((rule) => [rule.name, rule]))
  return {
    rules: { guardrail: byName(guardrails), datamasking: byName(masks) },
    failed: { guardrail: guardrails.status !== 'fulfilled', datamasking: masks.status !== 'fulfilled' },
  }
}

// The kinds whose list failed and that have a bound rule to link to, as the
// alert names them. Empty when no link is missing.
export function missingLinks(failed, bound) {
  return ['guardrail', 'datamasking'].filter((kind) => failed[kind] && bound.some((b) => b.kind === kind))
}
