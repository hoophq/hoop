import { useEffect, useMemo, useState } from 'react'
import { useNavigate, useSearchParams } from 'react-router-dom'
import { Box, Group, ScrollArea, Stack, Text, Title } from '@mantine/core'
import { ArrowLeft } from 'lucide-react'
import Alert from '@/components/Alert'
import Button from '@/components/Button'
import ConnectionsMultiSelect from '@/components/ConnectionsMultiSelect'
import FreeLicenseCallout from '@/components/FreeLicenseCallout'
import Modal from '@/components/Modal'
import PageLoader from '@/components/PageLoader'
import SidecarTargetPicker from '@/components/SidecarTargetPicker'
import MaskingGallery from '@/features/MaskingCatalog/MaskingGallery'
import { AddedBadge } from '@/features/MaskingCatalog/MaskingGallery'
import MaskingTemplateDetail from '@/features/MaskingCatalog/MaskingTemplateDetail'
import {
  GALLERY_TEMPLATES,
  activeDefaultTargets,
  agentDetectsNone,
  agentUndetected,
  defaultYieldsOn,
  countsTowardFreePlan,
  overFreeAgentLimit,
  templateListenerBlocked,
  templatePayload,
} from '@/features/MaskingCatalog/catalog'
import { useAgentsEnabled } from '@/modes/agents'
import { useSidecarStore } from '@/stores/useSidecarStore'
import { useUserStore } from '@/stores/useUserStore'
import { templateFormParams } from '@/utils/ruleTargets'
import { showSnackbar } from '@/utils/snackbar'
import DataMaskingForm from '../Create/DataMaskingForm'
import { AGENT_PROVIDER_REQUIRED, RULE_DRIVEN_PROVIDERS } from '../helpers'
import { useDataMaskingStore } from '../store'

const FREE_ROLES_LIMIT =
  'On Resource Roles, the free plan masks one type per rule, and this template has more. Remove the Resource Roles, or choose Customize to keep one type.'

// What the Resource Roles field says: how to use it, or why it is off.
function rolesDescription(template, provider) {
  if (!RULE_DRIVEN_PROVIDERS.includes(provider)) return AGENT_PROVIDER_REQUIRED
  if (agentDetectsNone(template, provider)) {
    return 'Your DLP provider, Microsoft Presidio, detects none of these types. Sidecars mask them.'
  }
  return 'Agent traffic. Your DLP provider masks these types on the Resource Roles you pick.'
}

function TemplateModal({ template, onClose, existing, atFreeLimit, freePlan, defaultTargets = [] }) {
  const navigate = useNavigate()
  const createRule = useDataMaskingStore((s) => s.createRule)
  const submitting = useDataMaskingStore((s) => s.submitting)
  // No listener is picked for the admin: a lane's bound rules replace its
  // own and inherited mask blocks, so which lanes get this template is theirs.
  const [targets, setTargets] = useState([])
  const agents = useAgentsEnabled()
  const redactProvider = useUserStore((s) => s.redactProvider)
  const [connectionIds, setConnectionIds] = useState([])
  const rolesReady = RULE_DRIVEN_PROVIDERS.includes(redactProvider) && !agentDetectsNone(template, redactProvider)
  const undetected = connectionIds.length > 0 ? agentUndetected(template, redactProvider) : []
  const overLimit = freePlan && connectionIds.length > 0 && overFreeAgentLimit(template)
  const yields = freePlan ? defaultYieldsOn(defaultTargets, targets) : []
  const replacesDefault = targets.some((t) =>
    defaultTargets.some((d) => d.sidecar_id === t.sidecar_id && d.listener_name === t.listener_name),
  )
  // A listener of another protocol would make the gateway refuse the save.
  const listenerBlocked = useMemo(() => templateListenerBlocked(template), [template])
  const customize = () =>
    navigate(`/features/data-masking/new?${templateFormParams(template, { targets, connectionIds })}`)

  const add = async () => {
    const { ok, error } = await createRule(templatePayload(template, { targets, connectionIds }))
    if (!ok) {
      showSnackbar({
        level: 'error',
        text: 'Failed to add the Data Masking rule.',
        description: error?.response?.data?.message,
      })
      return
    }
    showSnackbar({ level: 'success', text: `Data Masking rule "${template.id}" added.` })
    navigate('/features/data-masking')
  }

  return (
    <Modal
      opened
      onClose={onClose}
      title={
        <Group gap="xs">
          {template.title}
          {existing && <AddedBadge />}
        </Group>
      }
      size="lg"
      scrollAreaComponent={ScrollArea.Autosize}
    >
      <Stack gap="xl">
        <MaskingTemplateDetail template={template} />
        {agents && !existing && (
          <ConnectionsMultiSelect
            value={connectionIds}
            onChange={setConnectionIds}
            disabled={!rolesReady}
            description={rolesDescription(template, redactProvider)}
            error={overLimit ? FREE_ROLES_LIMIT : undefined}
          />
        )}
        {undetected.length > 0 && (
          <Alert color="amber" title="Some types stay unmasked on Resource Roles">
            {`Your DLP provider, Microsoft Presidio, does not detect ${undetected.join(', ')}. Sidecars mask them.`}
          </Alert>
        )}
        {!existing && (
          <SidecarTargetPicker
            value={targets}
            onChange={setTargets}
            listenerBlocked={listenerBlocked}
            label="Listeners"
            description="The listeners that hold this data. Leave it empty to add the rule without one."
          />
        )}
        {!existing && targets.length > 0 && (
          <Alert color="amber" title="This rule can replace masking on these listeners">
            On each listener you picked, this rule replaces the listener&apos;s own or inherited mask block
            {replacesDefault
              ? " and Hoop's default (email, phone, cards, bank accounts and credentials), which it runs now"
              : ''}
            . Other rules bound there stay. Types covered only by what it replaces stop being masked; Customize it
            to add them.
            {yields.length > 0 &&
              ` The free plan runs one mask rule per sidecar, so Hoop's default also stops on ${yields
                .map((t) => t.listener_name)
                .join(', ')}.`}
          </Alert>
        )}
        {atFreeLimit && !existing && (
          <Text size="sm" c="dimmed">
            The free plan includes one Data Masking rule. Remove yours or upgrade to add another.
          </Text>
        )}
        <Group justify="flex-end" gap="sm">
          {existing ? (
            <Button onClick={() => navigate(`/features/data-masking/edit/${existing.id}`)}>Open rule</Button>
          ) : (
            <>
              <Button variant="secondary" onClick={customize}>
                Customize
              </Button>
              <Button onClick={add} loading={submitting} disabled={atFreeLimit || overLimit}>
                Add rule
              </Button>
            </>
          )}
        </Group>
      </Stack>
    </Modal>
  )
}

function Gallery() {
  const navigate = useNavigate()
  const isFreeLicense = useUserStore((s) => s.isFreeLicense)
  const list = useDataMaskingStore((s) => s.list)
  const listStatus = useDataMaskingStore((s) => s.listStatus)
  const fetchList = useDataMaskingStore((s) => s.fetchList)
  const fetchSidecars = useSidecarStore((s) => s.fetchSidecars)
  const [selected, setSelected] = useState(null)

  useEffect(() => {
    fetchList()
    fetchSidecars()
  }, [fetchList, fetchSidecars])

  const byName = useMemo(() => new Map(list.map((r) => [r.name, r])), [list])
  const addedNames = useMemo(() => new Set(byName.keys()), [byName])

  if (listStatus === 'error') {
    return <PageLoader error h={300} message="Failed to load Data Masking rules." />
  }
  if (listStatus !== 'success' && list.length === 0) return <PageLoader h={300} />

  return (
    <Stack gap="xl">
      <Box>
        <Button
          variant="subtle"
          leftSection={<ArrowLeft size={16} />}
          onClick={() => navigate('/features/data-masking')}
          px={0}
          w="fit-content"
        >
          Back
        </Button>
      </Box>
      <Group justify="space-between" align="flex-start">
        <Stack gap="sm">
          <Title order={1}>Create a new Data Masking rule</Title>
          <Text size="md" c="dimmed">
            Start from a template for the data you protect, or from scratch.
          </Text>
        </Stack>
        <Button variant="secondary" onClick={() => navigate('/features/data-masking/new?scratch=1')}>
          Start from scratch
        </Button>
      </Group>
      {isFreeLicense && <FreeLicenseCallout message="The free plan includes one Data Masking rule." />}
      <MaskingGallery templates={GALLERY_TEMPLATES} addedNames={addedNames} onOpen={setSelected} />
      {selected && (
        <TemplateModal
          key={selected.id}
          template={selected}
          onClose={() => setSelected(null)}
          existing={byName.get(selected.id)}
          atFreeLimit={isFreeLicense && list.filter(countsTowardFreePlan).length >= 1}
          freePlan={isFreeLicense}
          defaultTargets={activeDefaultTargets(list)}
        />
      )}
    </Stack>
  )
}

// /features/data-masking/new: the gallery, or the form when a template was
// picked (?template=<id>, also the activation journey's links) or the admin
// starts blank.
export default function DataMaskingNew() {
  const [params] = useSearchParams()
  if (params.get('template') || params.get('scratch')) return <DataMaskingForm />
  return <Gallery />
}
