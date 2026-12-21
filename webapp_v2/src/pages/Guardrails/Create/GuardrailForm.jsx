import { useEffect } from 'react'
import { useNavigate, useParams, useSearchParams } from 'react-router-dom'
import { Box, Group, Stack, Text, Title } from '@mantine/core'
import { useDisclosure, useInViewport } from '@mantine/hooks'
import { ArrowLeft } from 'lucide-react'
import Button from '@/components/Button'
import EnterpriseBanner from '@/components/EnterpriseBanner'
import Modal from '@/components/Modal'
import PageLoader from '@/components/PageLoader'
import { PAGE_PADDING } from '@/layout/PageLayout'
import { useUserStore } from '@/stores/useUserStore'
import { decodeTargets } from '@/utils/ruleTargets'
import { useGuardrailsStore } from '../store'
import { findTemplate, templateToGuardrail } from '@/features/GuardrailCatalog/catalog'
import GuardrailFields from './GuardrailFields'
import { useGuardrailEditor } from './useGuardrailEditor'
import classes from './Create.module.css'

// Page shell around GuardrailFields; the sidecar dialog shares the editor and fields.

function FormFields({ guardrail, template, id, isEdit }) {
  const navigate = useNavigate()
  const { ref: sentinelRef, inViewport: headerInView } = useInViewport()
  const [deleteOpened, deleteModal] = useDisclosure(false)
  const isFreeLicense = useUserStore((s) => s.isFreeLicense)
  const back = () => navigate(isEdit ? '/guardrails' : '/guardrails/new')
  const done = () => navigate('/guardrails')
  const editor = useGuardrailEditor({ guardrail, template, id, isEdit, onSaved: done, onDeleted: done })

  const handleDelete = async () => {
    await editor.remove()
    deleteModal.close()
  }

  return (
    <Stack gap={0}>
      <Box>
        <Button
          variant="subtle"
          leftSection={<ArrowLeft size={16} />}
          onClick={back}
          px={0}
          w="fit-content"
          mb="xl"
        >
          Back
        </Button>
      </Box>

      {/* Pulled up by the shell header's height so it leaves the viewport when
          the sticky bar meets the header: useInViewport takes no rootMargin. */}
      <Box
        ref={sentinelRef}
        aria-hidden="true"
        pos="relative"
        top="calc(-1 * var(--app-shell-header-offset, 0rem))"
      />
      <Group
        justify="space-between"
        align="center"
        pos="sticky"
        top="var(--app-shell-header-offset, 0rem)"
        bg="var(--mantine-color-body)"
        py="md"
        mb="xl"
        mx={-PAGE_PADDING}
        px={PAGE_PADDING}
        className={classes.stickyHeader}
        data-scrolled={!headerInView || undefined}
      >
        <Title order={2} lts="-0.00625em">
          {isEdit ? 'Configure Guardrail' : 'Create a new Guardrail'}
        </Title>
        <Group gap="sm">
          {isEdit && (
            <Button variant="danger-light" onClick={deleteModal.open} disabled={editor.submitting}>
              Delete
            </Button>
          )}
          <Button onClick={editor.save} disabled={!editor.canSubmit} loading={editor.submitting}>
            Save
          </Button>
        </Group>
      </Group>

      {isFreeLicense && (
        <Box mb="xl">
          <EnterpriseBanner />
        </Box>
      )}

      <GuardrailFields editor={editor} />

      <Modal opened={deleteOpened} onClose={deleteModal.close} title="Delete Guardrail?">
        <Stack gap="lg">
          <Text size="sm">
            This action will permanently delete this Guardrail and cannot be undone. Every
            Resource Role and listener it applies to stops enforcing it. Are you sure you
            want to proceed?
          </Text>
          <Group justify="flex-end" gap="sm">
            <Button variant="subtle" onClick={deleteModal.close}>
              Cancel
            </Button>
            <Button variant="danger" onClick={handleDelete} loading={editor.submitting}>
              Delete
            </Button>
          </Group>
        </Stack>
      </Modal>
    </Stack>
  )
}

export default function GuardrailForm() {
  const { id } = useParams()
  const isEdit = Boolean(id)

  // /guardrails/new?template=<id>&connections=<ids>&targets=<json> seeds a catalog template
  // (the gallery's Customize, and the activation-journey cards). An unknown id
  // falls back to the blank form; the URL is the source of truth, so a refresh
  // re-seeds the same template.
  const [searchParams] = useSearchParams()
  const template = isEdit ? null : findTemplate(searchParams.get('template'))
  const templateConnectionIds = (searchParams.get('connections') ?? '').split(',').filter(Boolean)
  const seededGuardrail = template
    ? templateToGuardrail(template, {
        connection_ids: templateConnectionIds,
        sidecar_targets: decodeTargets(searchParams.get('targets')),
      })
    : null

  const active = useGuardrailsStore((s) => s.active)
  const activeStatus = useGuardrailsStore((s) => s.activeStatus)
  const fetchActive = useGuardrailsStore((s) => s.fetchActive)
  const clearActive = useGuardrailsStore((s) => s.clearActive)

  useEffect(() => {
    if (isEdit) fetchActive(id)
    return () => clearActive()
  }, [isEdit, id, fetchActive, clearActive])

  if (isEdit && (activeStatus === 'loading' || activeStatus === 'idle')) {
    return <PageLoader h={400} />
  }
  // A failed fetch leaves `active` null; rendering the form would present a
  // blank "edit" whose save overwrites the real guardrail with empty rules.
  if (isEdit && activeStatus === 'error') {
    return <Text c="red">Failed to load guardrail.</Text>
  }

  return (
    <FormFields
      key={isEdit ? (active?.id ?? id) : template ? `template-${template.id}` : 'new'}
      guardrail={isEdit ? active : seededGuardrail}
      template={template}
      id={id}
      isEdit={isEdit}
    />
  )
}
