import { useEffect, useMemo, useState } from 'react'
import { useNavigate, useSearchParams } from 'react-router-dom'
import { Box, Group, ScrollArea, Stack, Text, Title } from '@mantine/core'
import { ArrowLeft } from 'lucide-react'
import Button from '@/components/Button'
import ConnectionsMultiSelect from '@/components/ConnectionsMultiSelect'
import FreeLicenseCallout from '@/components/FreeLicenseCallout'
import Modal from '@/components/Modal'
import PageLoader from '@/components/PageLoader'
import SidecarTargetPicker from '@/components/SidecarTargetPicker'
import GuardrailGallery from '@/features/GuardrailCatalog/GuardrailGallery'
import TemplateDetail from '@/features/GuardrailCatalog/TemplateDetail'
import {
  availableTemplates,
  countsTowardFreePlan,
  templateListenerBlocked,
  templatePayload,
} from '@/features/GuardrailCatalog/catalog'
import { useAgentsEnabled } from '@/modes/agents'
import { usesConfigFile } from '@/pages/Sidecars/config'
import { useSidecarStore } from '@/stores/useSidecarStore'
import { useUserStore } from '@/stores/useUserStore'
import { templateFormParams } from '@/utils/ruleTargets'
import { showSnackbar } from '@/utils/snackbar'
import GuardrailForm from '../Create/GuardrailForm'
import { AGENT_DLP_REQUIRED, AGENT_ONLY_DLP_REQUIRED } from '../helpers'
import { useGuardrailsStore } from '../store'

// Every listener in the fleet that runs one of the template's protocols: what
// "add it" means when nobody picked a listener yet.
function matchingTargets(sidecars, template) {
  if (!template?.sidecar) return []
  return sidecars
    .filter((sc) => !usesConfigFile(sc))
    .flatMap((sc) =>
      (sc.configuration?.listeners ?? [])
        .filter((l) => l?.name && template.protocols.includes(l.protocol))
        .map((l) => ({ sidecar_id: sc.id, listener_name: l.name })),
    )
}

// Mounted per template (keyed by its id). Until the admin changes them, the
// targets follow the listeners that match it, so sidecars that load after the
// modal opened still count.
function TemplateModal({ template, onClose, existing, atFreeLimit }) {
  const navigate = useNavigate()
  const sidecars = useSidecarStore((s) => s.sidecars)
  const sidecarsLoading = useSidecarStore((s) => s.loading)
  const createGuardrail = useGuardrailsStore((s) => s.createGuardrail)
  const submitting = useGuardrailsStore((s) => s.submitting)
  const agents = useAgentsEnabled()
  const hasRedactCredentials = useUserStore((s) => s.hasRedactCredentials)
  const [picked, setTargets] = useState(null)
  const [connectionIds, setConnectionIds] = useState([])
  const targets = picked ?? matchingTargets(sidecars, template)
  // Only a Resource Role can run an agent-only template: without one the
  // Guardrail protects nothing and still takes the free plan's slot.
  const missingRole = !template.sidecar && connectionIds.length === 0
  // A listener of another protocol would make the gateway refuse the save.
  const listenerBlocked = useMemo(() => templateListenerBlocked(template), [template])
  const customize = () => navigate(`/guardrails/new?${templateFormParams(template, { targets, connectionIds })}`)

  const add = async () => {
    const { ok, error } = await createGuardrail(templatePayload(template, { targets, connectionIds }))
    if (!ok) {
      showSnackbar({
        level: 'error',
        text: 'Failed to add the Guardrail.',
        description: error?.response?.data?.message,
      })
      return
    }
    showSnackbar({
      level: 'success',
      text: `Guardrail "${template.id}" added.`,
    })
    navigate('/guardrails')
  }

  let rolesDescription = template.sidecar ? AGENT_DLP_REQUIRED : AGENT_ONLY_DLP_REQUIRED
  if (hasRedactCredentials) {
    rolesDescription = template.sidecar
      ? 'Agent traffic. The Resource Roles where this Guardrail applies.'
      : 'Agent traffic. Pick at least one Resource Role to add this Guardrail.'
  }

  let actions
  if (existing) {
    actions = <Button onClick={() => navigate(`/guardrails/edit/${existing.id}`)}>Open Guardrail</Button>
  } else {
    actions = (
      <>
        <Button variant="secondary" onClick={customize}>
          Customize
        </Button>
        <Button
          onClick={add}
          loading={submitting}
          disabled={atFreeLimit || missingRole || (Boolean(template.sidecar) && sidecarsLoading)}
        >
          Add Guardrail
        </Button>
      </>
    )
  }

  return (
    <Modal opened onClose={onClose} title={template.title} size="lg" scrollAreaComponent={ScrollArea.Autosize}>
      <Stack gap="xl">
        <TemplateDetail template={template} added={Boolean(existing)} />
        {agents && template.agent && !existing && (
          <ConnectionsMultiSelect
            value={connectionIds}
            onChange={setConnectionIds}
            required={!template.sidecar}
            disabled={!hasRedactCredentials}
            description={rolesDescription}
          />
        )}
        {template.sidecar && !existing && (
          <SidecarTargetPicker
            value={targets}
            onChange={setTargets}
            listenerBlocked={listenerBlocked}
            label="Listeners"
            description="Every listener that runs this protocol. Leave it empty to add the Guardrail without one."
          />
        )}
        {atFreeLimit && !existing && (
          <Text size="sm" c="dimmed">
            The free plan includes one Guardrail. Remove yours or upgrade to add another.
          </Text>
        )}
        <Group justify="flex-end" gap="sm">
          {actions}
        </Group>
      </Stack>
    </Modal>
  )
}

function Gallery() {
  const navigate = useNavigate()
  const agents = useAgentsEnabled()
  const isFreeLicense = useUserStore((s) => s.isFreeLicense)
  const list = useGuardrailsStore((s) => s.list)
  const listStatus = useGuardrailsStore((s) => s.listStatus)
  const fetchList = useGuardrailsStore((s) => s.fetchList)
  const fetchSidecars = useSidecarStore((s) => s.fetchSidecars)
  const [selected, setSelected] = useState(null)

  useEffect(() => {
    fetchList()
    fetchSidecars()
  }, [fetchList, fetchSidecars])

  const templates = useMemo(() => availableTemplates({ agents }), [agents])
  const byName = useMemo(() => new Map(list.map((g) => [g.name, g])), [list])
  const addedNames = useMemo(() => new Set(byName.keys()), [byName])

  if (listStatus === 'error') {
    return <PageLoader error h={300} message="Failed to load Guardrails." />
  }
  if (listStatus !== 'success' && list.length === 0) return <PageLoader h={300} />

  return (
    <Stack gap="xl">
      <Box>
        <Button
          variant="subtle"
          leftSection={<ArrowLeft size={16} />}
          onClick={() => navigate('/guardrails')}
          px={0}
          w="fit-content"
        >
          Back
        </Button>
      </Box>
      <Group justify="space-between" align="flex-start">
        <Stack gap="sm">
          <Title order={1}>Create a new Guardrail</Title>
          <Text size="md" c="dimmed">
            Start from a template for your protocol and compliance needs, or from scratch.
          </Text>
        </Stack>
        <Button variant="secondary" onClick={() => navigate('/guardrails/new?scratch=1')}>
          Start from scratch
        </Button>
      </Group>
      {isFreeLicense && <FreeLicenseCallout message="The free plan includes one Guardrail with one rule." />}
      <GuardrailGallery templates={templates} addedNames={addedNames} onOpen={setSelected} />
      {selected && (
        <TemplateModal
          key={selected.id}
          template={selected}
          onClose={() => setSelected(null)}
          existing={byName.get(selected.id)}
          atFreeLimit={isFreeLicense && list.filter(countsTowardFreePlan).length >= 1}
        />
      )}
    </Stack>
  )
}

// /guardrails/new: the gallery, or the form when a template was picked
// (?template=<id>, also what older links carry) or the admin starts blank.
export default function GuardrailNew() {
  const [params] = useSearchParams()
  if (params.get('template') || params.get('scratch')) return <GuardrailForm />
  return <Gallery />
}
