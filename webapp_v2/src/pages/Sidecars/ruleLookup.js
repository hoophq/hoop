// The answers of the guardrail and masking lists, by rule name. `failed`
// when either list could not be read: its rules then have no Edit link.
export function rulesLookup([guardrails, masks]) {
  const byName = (r) => new Map((r.status === 'fulfilled' ? (r.value.data ?? []) : []).map((rule) => [rule.name, rule]))
  return {
    rules: { guardrail: byName(guardrails), datamasking: byName(masks) },
    failed: guardrails.status !== 'fulfilled' || masks.status !== 'fulfilled',
  }
}
