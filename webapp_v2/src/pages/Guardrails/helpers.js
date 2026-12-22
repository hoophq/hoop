// Agents enforce guardrails through a DLP provider; has_redact_credentials
// says whether one is configured. Sidecars need none.
export const AGENT_DLP_REQUIRED =
  'Guardrails for agent resources need a DLP provider (alcatraz, Microsoft Presidio or Google Cloud DLP). Sidecars enforce Guardrails without one.'

// The same, for a template that only an agent can run.
export const AGENT_ONLY_DLP_REQUIRED =
  'This Guardrail needs a DLP provider on the agent: alcatraz, Microsoft Presidio or Google Cloud DLP.'
