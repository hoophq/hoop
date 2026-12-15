import { useEffect, useMemo, useState } from 'react'
import { useNavigate, useSearchParams } from 'react-router-dom'
import { Box, Group, ScrollArea, Stack, Text, Title } from '@mantine/core'
import { ArrowLeft } from 'lucide-react'
import Button from '@/components/Button'
import FreeLicenseCallout from '@/components/FreeLicenseCallout'
import Modal from '@/components/Modal'
import PageLoader from '@/components/PageLoader'
import SidecarTargetPicker from '@/components/SidecarTargetPicker'
import MaskingGallery from '@/features/MaskingCatalog/MaskingGallery'
import MaskingTemplateDetail from '@/features/MaskingCatalog/MaskingTemplateDetail'
import {
  TEMPLATES,
  countsTowardFreePlan,
  templateListenerBlocked,
  templatePayload,
} from '@/features/MaskingCatalog/catalog'
import { usesConfigFile } from '@/pages/Sidecars/config'
import { useSidecarStore } from '@/stores/useSidecarStore'
import { useUserStore } from '@/stores/useUserStore'
import { showSnackbar } from '@/utils/snackbar'
import DataMaskingForm from '../Create/DataMaskingForm'
import { useDataMaskingStore } from '../store'

// A listener a default template targets when nobody picked one: every
// listener of its protocols. A regional template starts with none: which
// lanes hold that market's data is the admin's call.
function matchingTargets(sidecars, template) {
  if (!template.default) return []
  return sidecars
    .filter((sc) => !usesConfigFile(sc))
    .flatMap((sc) =>
      (sc.configuration?.listeners ?? [])
        .filter((l) => l?.name && template.protocols.includes(l.protocol))
        .map((l) => ({ sidecar_id: sc.id, listener_name: l.name })),
    )
}

function TemplateModal({ template, onClose, existing, atFreeLimit }) {
  const navigate = useNavigate()
  const sidecars = useSidecarStore((s) => s.sidecars)
  const sidecarsLoading = useSidecarStore((s) => s.loading)
  const createRule = useDataMaskingStore((s) => s.createRule)
  const submitting = useDataMaskingStore((s) => s.submitting)
  const [picked, setTargets] = useState(null)
  const targets = picked ?? matchingTargets(sidecars, template)
  // A listener of another protocol would make the gateway refuse the save.
  const listenerBlocked = useMemo(() => templateListenerBlocked(template), [template])
  const customize = () => navigate(`/features/data-masking/new?template=${encodeURIComponent(template.id)}`)

  const add = async () => {
    const { ok, error } = await createRule(templatePayload(template, { targets }))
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
    <Modal opened onClose={onClose} title={template.title} size="lg" scrollAreaComponent={ScrollArea.Autosize}>
      <Stack gap="xl">
        <MaskingTemplateDetail template={template} added={Boolean(existing)} />
        {!existing && (
          <SidecarTargetPicker
            value={targets}
            onChange={setTargets}
            listenerBlocked={listenerBlocked}
            label="Listeners"
            description="The listeners that hold this data. Leave it empty to add the rule without one."
          />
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
              <Button onClick={add} loading={submitting} disabled={atFreeLimit || sidecarsLoading}>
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
            Start from a template for the data your listeners hold, or from scratch.
          </Text>
        </Stack>
        <Button variant="secondary" onClick={() => navigate('/features/data-masking/new?scratch=1')}>
          Start from scratch
        </Button>
      </Group>
      {isFreeLicense && <FreeLicenseCallout message="The free plan includes one Data Masking rule." />}
      <MaskingGallery templates={TEMPLATES} addedNames={addedNames} onOpen={setSelected} />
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

// /features/data-masking/new: the gallery, or the form when a template was
// picked (?template=<id>, also the activation journey's links) or the admin
// starts blank.
export default function DataMaskingNew() {
  const [params] = useSearchParams()
  if (params.get('template') || params.get('scratch')) return <DataMaskingForm />
  return <Gallery />
}
