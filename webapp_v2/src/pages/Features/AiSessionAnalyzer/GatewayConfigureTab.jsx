import { useState } from 'react'
import { Box, Group, SimpleGrid, Stack, Text } from '@mantine/core'
import { PencilRuler, TriangleAlert } from 'lucide-react'
import Alert from '@/components/Alert'
import Button from '@/components/Button'
import DocsBtnCallOut from '@/components/DocsBtnCallOut'
import PasswordInput from '@/components/PasswordInput'
import SelectionCard from '@/components/SelectionCard'
import TextInput from '@/components/TextInput'
import { showSnackbar } from '@/utils/snackbar'
import { useAiSessionAnalyzerStore } from './store'
import SectionRow from './components/SectionRow'

// The logos live in the CLJS bundle: `/images` is proxied to shadow-cljs in dev
// and served by the gateway in production, so nothing needs copying here.
const PROVIDERS = [
  {
    // The model Hoop hosts (DEP-161). The gateway signs each request, so it
    // takes no model, URL or key.
    id: 'hoop',
    label: 'Hoop',
    image: '/images/hoop-branding/SVG/hoop-symbol_black.svg',
    hosted: true,
  },
  {
    id: 'azure-openai',
    label: 'Azure OpenAI',
    image: '/images/azure-logo.svg',
    docsUrl: 'https://ai.azure.com/catalog/models',
    requiresApiUrl: true,
  },
  {
    id: 'anthropic',
    label: 'Anthropic',
    image: '/images/anthropic-logo.svg',
    docsUrl: 'https://platform.claude.com/docs/en/about-claude/models/overview',
  },
  {
    id: 'openai',
    label: 'OpenAI',
    image: '/images/openai-logo.svg',
    docsUrl: 'https://developers.openai.com/api/docs/models',
  },
  {
    id: 'custom',
    label: 'Custom',
    icon: PencilRuler,
    requiresApiUrl: true,
  },
]

// The gateway uses the Hoop model when none is saved (aianalyzer.OrgProvider).
// Why: journeys/sidecar-with-ai-analyzer.md.
const DEFAULT_PROVIDER = 'hoop'

const emptyDraft = () => ({ model: '', apiKey: '', apiUrl: '' })

// The GATEWAY's provider, stored once per organization in private.ai_providers
// and read by gateway/aianalyzer and gateway/transport/client.go. A sidecar
// reads none of it: its provider lives in its own document, per sidecar, and
// its credential is a path on its own filesystem.
// With sidecars too, the section says this provider is for Agent sessions only:
// one line about the provider, in the provider section, not above the form.
const PROVIDER_HELP = 'Pick a market model, or a custom one that follows the OpenAI API.'
const PROVIDER_SCOPE = ' It analyzes Agent sessions. Each Sidecar sets its provider in its own configuration.'

export default function GatewayConfigureTab({ onSaved, mixed = false }) {
  const provider = useAiSessionAnalyzerStore((s) => s.provider)
  const submitting = useAiSessionAnalyzerStore((s) => s.submitting)
  const saveProvider = useAiSessionAnalyzerStore((s) => s.saveProvider)

  // The page only renders its tabs once the provider fetch has settled, so the
  // saved configuration is available to seed the form on mount.
  const [providerId, setProviderId] = useState(() => provider?.provider ?? DEFAULT_PROVIDER)
  const [draft, setDraft] = useState(() => ({
    model: provider?.model ?? '',
    apiKey: provider?.api_key ?? '',
    apiUrl: provider?.api_url ?? '',
  }))
  // Switching providers stashes what was typed for the outgoing one, so an
  // admin comparing two providers does not lose the credentials of either.
  const [drafts, setDrafts] = useState(() =>
    provider?.provider
      ? {
          [provider.provider]: {
            model: provider.model ?? '',
            apiKey: provider.api_key ?? '',
            apiUrl: provider.api_url ?? '',
          },
        }
      : {},
  )

  const selected = PROVIDERS.find((p) => p.id === providerId) ?? PROVIDERS[0]
  const setField = (patch) => setDraft((d) => ({ ...d, ...patch }))

  const handleProviderChange = (nextId) => {
    if (nextId === providerId) return
    setDrafts((cache) => ({ ...cache, [providerId]: draft }))
    setDraft(drafts[nextId] ?? emptyDraft())
    setProviderId(nextId)
  }

  const handleSave = async () => {
    if (selected.hosted) {
      await save({ provider: providerId })
      return
    }
    if (!draft.model.trim()) {
      showSnackbar({ level: 'error', text: 'Model is required.' })
      return
    }
    if (!draft.apiKey.trim()) {
      showSnackbar({ level: 'error', text: 'API Key is required.' })
      return
    }
    if (selected.requiresApiUrl && !draft.apiUrl.trim()) {
      showSnackbar({ level: 'error', text: 'API URL is required for this provider.' })
      return
    }

    await save({
      provider: providerId,
      model: draft.model,
      api_key: draft.apiKey,
      // Providers with a fixed endpoint carry no URL, but the field is always
      // sent so switching from a custom provider clears the previous value.
      api_url: selected.requiresApiUrl ? draft.apiUrl : '',
    })
  }

  const save = async (payload) => {
    const { ok, error } = await saveProvider(payload)
    if (ok) {
      showSnackbar({ level: 'success', text: 'Configuration saved.' })
      onSaved?.()
    } else {
      showSnackbar({
        level: 'error',
        text: 'Failed to save provider configuration',
        description: error?.response?.data?.message || error?.message,
      })
    }
  }

  return (
    <Stack gap="xxlAlt" pb="xl">
      <SectionRow title="Select your provider" description={mixed ? PROVIDER_HELP + PROVIDER_SCOPE : PROVIDER_HELP}>
        <Box maw={600}>
          <SimpleGrid cols={{ base: 1, xs: 2, md: 3 }} spacing="sm">
            {PROVIDERS.map((p) => (
              <SelectionCard
                key={p.id}
                icon={p.icon}
                image={p.image}
                title={p.label}
                selected={providerId === p.id}
                onClick={() => handleProviderChange(p.id)}
              />
            ))}
          </SimpleGrid>
        </Box>
      </SectionRow>

      {selected.hosted ? (
        <SectionRow title="Hoop model" description="Hoop hosts this model. It needs no model name or API key.">
          <Stack gap="md" maw={600}>
            <Alert color="yellow" variant="light" icon={<TriangleAlert size={16} />}>
              <Text size="sm">
                Session text, which can contain personal data, is sent to Hoop for classification. To keep it in your
                network, select another provider. HTTP, Kubernetes and MCP connections are not analyzed with this model yet.
              </Text>
            </Alert>
            <Group justify="flex-start">
              <Button onClick={handleSave} loading={submitting} disabled={submitting}>
                Save
              </Button>
            </Group>
          </Stack>
        </SectionRow>
      ) : (
        <SectionRow
          title={`${selected.label} configuration`}
          description="Set your provider model and API key to enable AI features."
          callout={selected.docsUrl && <DocsBtnCallOut text="See supported AI models" href={selected.docsUrl} />}
        >
          <Stack gap="md" maw={600}>
            {selected.requiresApiUrl && (
              <TextInput
                label="API URL"
                placeholder="https://your-endpoint.openai.azure.com/"
                value={draft.apiUrl}
                onChange={(e) => setField({ apiUrl: e.currentTarget.value })}
              />
            )}
            <TextInput
              label="Model"
              placeholder="Enter model name (e.g. gpt-4o)"
              value={draft.model}
              onChange={(e) => setField({ model: e.currentTarget.value })}
            />
            <PasswordInput
              label="API Key"
              placeholder="Insert your API Key"
              value={draft.apiKey}
              onChange={(e) => setField({ apiKey: e.currentTarget.value })}
            />
            <Group justify="flex-start">
              <Button onClick={handleSave} loading={submitting} disabled={submitting}>
                Save
              </Button>
            </Group>
          </Stack>
        </SectionRow>
      )}
    </Stack>
  )
}
