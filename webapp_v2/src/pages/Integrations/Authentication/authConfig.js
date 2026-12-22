// Form state <-> GET/PUT /serverconfig/auth, as webapp/integrations/authentication/events.cljs.
// A value the API leaves out stays null, so the PUT body matches the CLJS one key for key.

export const DEFAULT_CLIENT_ASSERTION_FILE = '/var/run/secrets/hoop/idp/token'
const DEFAULT_SCOPES = ['openid', 'email', 'profile']
const PINGFEDERATE_SCOPES = ['groups']

export const PROVIDERS = [
  { id: 'auth0', name: 'Auth0', image: '/icons/identity-providers/auth0.svg' },
  { id: 'aws-cognito', name: 'AWS Cognito', image: '/icons/identity-providers/aws-cognito.svg' },
  { id: 'azure', name: 'Azure', image: '/icons/identity-providers/azure.svg' },
  { id: 'google', name: 'Google', image: '/icons/identity-providers/google.svg' },
  { id: 'jumpcloud', name: 'JumpCloud', image: '/icons/identity-providers/jumpcloud.svg' },
  { id: 'okta', name: 'Okta', image: '/icons/identity-providers/okta.svg' },
  { id: 'pingfederate', name: 'PingFederate' },
  { id: 'other', name: 'Other' },
]

const isIdpMethod = (method) => method === 'oidc' || method === 'saml'
const blank = (value) => value == null || String(value).trim() === ''

export function fromApi(data = {}) {
  const oidc = data.oidc_config ?? {}
  const saml = data.saml_config ?? {}
  return {
    authMethod: isIdpMethod(data.auth_method) ? 'identity-provider' : 'local',
    protocol: isIdpMethod(data.auth_method) ? data.auth_method : 'oidc',
    selectedProvider: blank(data.provider_name) ? 'other' : data.provider_name,
    oidc: {
      clientId: oidc.client_id ?? null,
      clientAuth: blank(oidc.client_assertion_file) ? 'secret' : 'federated-token',
      clientSecret: oidc.client_secret ?? null,
      clientAssertionFile: oidc.client_assertion_file ?? null,
      scopes: oidc.scopes ?? null,
      scopesAutoSeeded: false,
      audience: oidc.audience ?? null,
      groupsClaim: oidc.groups_claim ?? null,
      issuerUrl: oidc.issuer_url ?? null,
    },
    saml: {
      idpMetadataUrl: saml.idp_metadata_url ?? null,
      groupsClaim: saml.groups_claim ?? null,
    },
    adminRole: data.admin_role_name ?? null,
    auditorRole: data.auditor_role_name ?? null,
    apiKey: { secret: data.api_key ?? null, newlyGenerated: false },
    localAuthEnabled: data.webapp_users_management_status === 'active',
  }
}

// PingFederate sends groups only when asked: picking it seeds the `groups`
// scope, and leaving it takes the seed back unless the admin changed it.
export function selectProvider(form, provider) {
  const { scopes, scopesAutoSeeded } = form.oidc
  let oidc = form.oidc
  if (provider === 'pingfederate' && !scopes?.length) {
    oidc = { ...oidc, scopes: PINGFEDERATE_SCOPES, scopesAutoSeeded: true }
  } else if (
    provider !== 'pingfederate' &&
    scopesAutoSeeded &&
    scopes?.length === 1 &&
    scopes[0] === PINGFEDERATE_SCOPES[0]
  ) {
    oidc = { ...oidc, scopes: [], scopesAutoSeeded: false }
  }
  return { ...form, selectedProvider: provider, oidc }
}

export function selectClientAuth(form, clientAuth) {
  const oidc = { ...form.oidc, clientAuth }
  if (clientAuth === 'federated-token' && blank(oidc.clientAssertionFile)) {
    oidc.clientAssertionFile = DEFAULT_CLIENT_ASSERTION_FILE
  }
  return { ...form, oidc }
}

export function buildAuthPayload(form) {
  const isIdp = form.authMethod === 'identity-provider'
  const protocol = form.protocol || 'oidc'
  const { oidc, saml } = form
  const payload = {
    auth_method: isIdp ? protocol : 'local',
    admin_role_name: form.adminRole ?? null,
    auditor_role_name: form.auditorRole ?? null,
    webapp_users_management_status: form.localAuthEnabled ? 'active' : 'inactive',
    provider_name: form.selectedProvider ?? null,
    oidc_config:
      isIdp && protocol === 'oidc'
        ? {
            ...(oidc.clientAuth === 'federated-token'
              ? { client_assertion_file: oidc.clientAssertionFile ?? null }
              : { client_secret: oidc.clientSecret ?? null }),
            client_id: oidc.clientId ?? null,
            audience: oidc.audience ?? null,
            groups_claim: oidc.groupsClaim ?? 'groups',
            issuer_url: oidc.issuerUrl ?? null,
            scopes: oidc.scopes ?? DEFAULT_SCOPES,
          }
        : null,
    saml_config:
      isIdp && protocol === 'saml'
        ? { idp_metadata_url: saml.idpMetadataUrl ?? null, groups_claim: saml.groupsClaim ?? 'groups' }
        : null,
  }
  // Only a key from POST /serverconfig/auth/apikey: the gateway refuses any other.
  if (form.apiKey.newlyGenerated) payload.rollout_api_key = form.apiKey.secret
  return payload
}
