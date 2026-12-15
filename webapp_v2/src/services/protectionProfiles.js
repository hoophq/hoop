import api from './api'

export const protectionProfilesService = {
  // GET /orgs/protection-profile → { profile, attribute_name, outdated }. outdated: the
  // org holds the pack's rules from before they moved to the guardrail templates.
  get: () => api.get('/orgs/protection-profile').then((r) => r.data),
  // PUT /orgs/protection-profile — profile null means manual configuration.
  // source is required by the API for analytics: 'onboarding' | 'settings' | 'sidecar'
  update: ({ profile, source }) =>
    api.put('/orgs/protection-profile', { profile, source }).then((r) => r.data),
}
