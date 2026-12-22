import { SimpleGrid, Stack } from '@mantine/core'
import { BookLock, FileKey, GlobeLock, KeyRound, Server, Shield } from 'lucide-react'
import DocsBtnCallOut from '@/components/DocsBtnCallOut'
import PasswordInput from '@/components/PasswordInput'
import SectionRow from '@/components/SectionRow'
import SelectionCard from '@/components/SelectionCard'
import Switch from '@/components/Switch'
import TagsInput from '@/components/TagsInput'
import TextInput from '@/components/TextInput'
import { docsUrl } from '@/utils/docsUrl'
import { PROVIDERS } from './authConfig'
import { useAuthConfigStore } from './store'

const PROVIDER_ICONS = { pingfederate: Server, other: GlobeLock }
const SCOPE_OPTIONS = ['email', 'profile', 'groups']

const inputValue = (fn) => (event) => fn(event.currentTarget.value)

function OidcForm({ oidc }) {
  const setOidcField = useAuthConfigStore((s) => s.setOidcField)
  const setClientAuth = useAuthConfigStore((s) => s.setClientAuth)
  const federated = oidc.clientAuth === 'federated-token'

  return (
    <>
      <SectionRow title="Application" description="The OAuth application your identity provider issued for Hoop.">
        <Stack gap="md">
          <TextInput
            label="Client ID"
            description="OAuth application identifier from your identity provider."
            value={oidc.clientId ?? ''}
            onChange={inputValue((v) => setOidcField('clientId', v))}
          />
          <TextInput
            label="Issuer URL"
            description="The base URL where authentication endpoints are discovered."
            placeholder="https://example.auth0.com/"
            value={oidc.issuerUrl ?? ''}
            onChange={inputValue((v) => setOidcField('issuerUrl', v))}
          />
        </Stack>
      </SectionRow>

      <SectionRow title="Client authentication" description="How Hoop authenticates to your identity provider.">
        <Stack gap="md">
          <SelectionCard
            icon={KeyRound}
            title="Client secret"
            description="A secret created in your identity provider"
            selected={!federated}
            onClick={() => setClientAuth('secret')}
          />
          <SelectionCard
            icon={FileKey}
            title="Federated token"
            description="A token file that your identity provider trusts, such as a Kubernetes service account token with an Entra ID federated credential. No secret to rotate."
            selected={federated}
            onClick={() => setClientAuth('federated-token')}
          />
          {federated ? (
            <TextInput
              label="Token file"
              description="The path the gateway operator set in IDP_CLIENT_ASSERTION_FILE. The helm chart mounts the token here with idpFederatedToken.enabled."
              value={oidc.clientAssertionFile ?? ''}
              onChange={inputValue((v) => setOidcField('clientAssertionFile', v))}
            />
          ) : (
            <PasswordInput
              label="Client secret"
              value={oidc.clientSecret ?? ''}
              onChange={inputValue((v) => setOidcField('clientSecret', v))}
            />
          )}
        </Stack>
      </SectionRow>

      <SectionRow title="Scopes and claims" description="What Hoop asks for at sign-in and where it reads groups.">
        <Stack gap="md">
          <TagsInput
            label="Custom scopes (Optional)"
            description="Additional OAuth scopes to request during login."
            data={SCOPE_OPTIONS}
            value={oidc.scopes ?? []}
            onChange={(v) => setOidcField('scopes', v)}
          />
          <TextInput
            label="Audience (Optional)"
            description="API identifier for token validation, required by some providers such as Auth0."
            placeholder="https://api.example.com"
            value={oidc.audience ?? ''}
            onChange={inputValue((v) => setOidcField('audience', v))}
          />
          <TextInput
            label="Groups claim (Optional)"
            description="The claim that carries the user's groups. Defaults to groups."
            placeholder="e.g. company-groups"
            value={oidc.groupsClaim ?? ''}
            onChange={inputValue((v) => setOidcField('groupsClaim', v))}
          />
        </Stack>
      </SectionRow>
    </>
  )
}

function SamlForm({ saml }) {
  const setSamlField = useAuthConfigStore((s) => s.setSamlField)
  return (
    <SectionRow title="SAML metadata" description="Where Hoop reads your identity provider's SAML settings.">
      <Stack gap="md">
        <TextInput
          label="IdP metadata URL"
          description="The URL of your identity provider's SAML metadata document."
          placeholder="https://example.auth0.com/samlp/metadata/..."
          value={saml.idpMetadataUrl ?? ''}
          onChange={inputValue((v) => setSamlField('idpMetadataUrl', v))}
        />
        <TextInput
          label="Groups claim (Optional)"
          description="The claim that carries the user's groups. Defaults to groups."
          placeholder="e.g. company-groups"
          value={saml.groupsClaim ?? ''}
          onChange={inputValue((v) => setSamlField('groupsClaim', v))}
        />
      </Stack>
    </SectionRow>
  )
}

function LocalAuthRow({ enabled }) {
  const setField = useAuthConfigStore((s) => s.setField)
  return (
    <SectionRow
      title="Hoop local authentication"
      description="Turn off Hoop native authentication to manage it only with identity providers."
    >
      <Switch
        label="Enable local authentication"
        description="When turned on, the users list can be outdated until users sign up."
        checked={enabled}
        onChange={(e) => setField('localAuthEnabled', e.currentTarget.checked)}
      />
    </SectionRow>
  )
}

export default function GeneralTab() {
  const form = useAuthConfigStore((s) => s.form)
  const setAuthMethod = useAuthConfigStore((s) => s.setAuthMethod)
  const setProtocol = useAuthConfigStore((s) => s.setProtocol)
  const setProvider = useAuthConfigStore((s) => s.setProvider)
  const isIdp = form.authMethod === 'identity-provider'

  return (
    <Stack gap="xxlAlt">
      <SectionRow
        title="Authentication method"
        description="Choose how to authenticate and manage users."
        callout={<DocsBtnCallOut href={docsUrl.setup.configuration.identityProviders} text="Read the identity provider docs" />}
      >
        <Stack gap="md">
          <SelectionCard
            icon={BookLock}
            title="Local authentication"
            description="Create and manage accounts directly in Hoop"
            selected={!isIdp}
            onClick={() => setAuthMethod('local')}
          />
          <SelectionCard
            icon={GlobeLock}
            title="Identity provider"
            description="Integrate with your existing SSO solution (Auth0, Okta, Google and more)"
            selected={isIdp}
            onClick={() => setAuthMethod('identity-provider')}
          />
        </Stack>
      </SectionRow>

      {isIdp && (
        <>
          <SectionRow title="Protocol" description="Choose the authentication protocol for your identity provider.">
            <Stack gap="md">
              <SelectionCard
                icon={KeyRound}
                title="OIDC"
                description="OpenID Connect, the standard protocol using a client ID with a secret or a federated token"
                selected={form.protocol === 'oidc'}
                onClick={() => setProtocol('oidc')}
              />
              <SelectionCard
                icon={Shield}
                title="SAML 2.0"
                description="Enterprise protocol using XML metadata from your identity provider"
                selected={form.protocol === 'saml'}
                onClick={() => setProtocol('saml')}
              />
            </Stack>
          </SectionRow>

          <SectionRow
            title="Identity provider"
            description="Choose the identity provider that manages your organization's user accounts."
          >
            <SimpleGrid cols={{ base: 1, sm: 3 }} spacing="md">
              {PROVIDERS.map((provider) => (
                <SelectionCard
                  key={provider.id}
                  image={provider.image}
                  icon={provider.image ? undefined : PROVIDER_ICONS[provider.id]}
                  title={provider.name}
                  selected={form.selectedProvider === provider.id}
                  onClick={() => setProvider(provider.id)}
                />
              ))}
            </SimpleGrid>
          </SectionRow>

          {form.protocol === 'saml' ? <SamlForm saml={form.saml} /> : <OidcForm oidc={form.oidc} />}
          <LocalAuthRow enabled={form.localAuthEnabled} />
        </>
      )}
    </Stack>
  )
}
