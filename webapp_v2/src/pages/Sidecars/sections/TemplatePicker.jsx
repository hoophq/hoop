import { useEffect, useMemo, useState } from 'react'
import { Box, Group, ScrollArea, Stack, Text, Title } from '@mantine/core'
import { ArrowLeft } from 'lucide-react'
import Button from '@/components/Button'
import PageLoader from '@/components/PageLoader'
import GuardrailGallery from '@/features/GuardrailCatalog/GuardrailGallery'
import TemplateDetail from '@/features/GuardrailCatalog/TemplateDetail'
import { TEMPLATES, catalogProtocolLabel, templatePayload } from '@/features/GuardrailCatalog/catalog'
import { guardrailsService } from '@/services/guardrails'
import { showSnackbar } from '@/utils/snackbar'
import { RULE_APIS, applyBindings, lanesAsTargets, lanesFor, ruleErrorMessage } from '../rules'

const SIDECAR_TEMPLATES = TEMPLATES.filter((t) => t.sidecar)

// The Templates tab of the Guardrails dialog. On a listener it shows what its
// protocol runs; on a sidecar, every template, those its listeners run first.
export default function TemplatePicker({ sidecar, lanes, listener, scope, onClose, onCustomize, onSaved }) {
  const api = RULE_APIS.guardrails
  const [rules, setRules] = useState([])
  const [status, setStatus] = useState('loading')
  const [selected, setSelected] = useState(null)
  const [saving, setSaving] = useState(false)

  useEffect(() => {
    let cancelled = false
    api
      .list()
      .then((list) => {
        if (cancelled) return
        setRules(list)
        setStatus('ready')
      })
      .catch(() => {
        if (!cancelled) setStatus('error')
      })
    return () => {
      cancelled = true
    }
  }, [api])

  const protocols = useMemo(() => {
    const byName = new Map((sidecar.configuration?.listeners ?? []).map((l) => [l.name, l.protocol]))
    return [...new Set(lanes.map((name) => byName.get(name)).filter(Boolean))]
  }, [sidecar, lanes])
  const byName = useMemo(() => new Map(rules.map((r) => [r.name, r])), [rules])
  // The listeners in scope that run a template and do not have it yet. A
  // template is added only when none is left: one bound listener of several
  // does not cover the rest.
  const missingLanes = useMemo(() => {
    const bound = new Set(
      (sidecar.bound_rules ?? []).filter((b) => b.kind === 'guardrail').map((b) => `${b.rule_name}/${b.listener_name}`),
    )
    return (template) => lanesFor(template, sidecar, lanes).filter((l) => !bound.has(`${template.id}/${l}`))
  }, [sidecar, lanes])
  const addedNames = useMemo(
    () =>
      new Set(
        SIDECAR_TEMPLATES.filter((t) => lanesFor(t, sidecar, lanes).length > 0 && missingLanes(t).length === 0).map(
          (t) => t.id,
        ),
      ),
    [sidecar, lanes, missingLanes],
  )

  if (status === 'loading') return <PageLoader h={240} />
  if (status === 'error') {
    return (
      <Text size="sm" c="red" px="lgAlt">
        Failed to load the Guardrails.
      </Text>
    )
  }

  const add = async () => {
    const targetLanes = missingLanes(selected)
    setSaving(true)
    const existing = byName.get(selected.id)
    let error = null
    if (existing) {
      const failed = await applyBindings(api, sidecar, targetLanes, [{ rule: existing, on: true }])
      error = failed[0]?.error ?? null
    } else {
      try {
        await guardrailsService.create(
          templatePayload(selected, {
            targets: lanesAsTargets(sidecar, targetLanes),
          }),
        )
      } catch (err) {
        error = err
      }
    }
    setSaving(false)
    if (error) {
      showSnackbar({
        level: 'error',
        text: 'Failed to add the Guardrail.',
        description: ruleErrorMessage(error),
      })
      return
    }
    onSaved()
    showSnackbar({
      level: 'success',
      text: `Guardrail "${selected.id}" added to ${scope}.`,
    })
    onClose()
  }

  if (selected) {
    const added = addedNames.has(selected.id)
    // A sidecar-wide add binds to the listeners that run the template.
    const fits = lanesFor(selected, sidecar, lanes).length > 0
    // Add binds the org's rule of this name when there is one, which an
    // admin may have edited: show that rule, not the catalog's.
    const existing = byName.get(selected.id)
    const shown = existing
      ? {
          ...selected,
          sidecar: existing.sidecar_spec ?? null,
          agent: { input: existing.input, output: existing.output },
        }
      : selected
    return (
      <Stack gap="lg">
        <ScrollArea.Autosize mah={480} type="auto">
          <Stack gap="md" px="lgAlt">
            <Box>
              <Button
                variant="subtle"
                leftSection={<ArrowLeft size={16} />}
                onClick={() => setSelected(null)}
                px={0}
                w="fit-content"
              >
                All templates
              </Button>
            </Box>
            <Title order={3}>{selected.title}</Title>
            <TemplateDetail template={shown} added={added} />
            {existing?.managed_by && !added && (
              <Text size="sm" c="dimmed">
                Your Compliance Pack holds this Guardrail. It reaches this sidecar through the pack attribute.
              </Text>
            )}
            {existing && !existing.managed_by && !added && (
              <Text size="sm" c="dimmed">
                Your organization already has this Guardrail. Add uses it as it is saved now.
              </Text>
            )}
            {!fits && (
              <Text size="sm" c="dimmed">
                {`No listener on ${scope} runs ${selected.protocols.map(catalogProtocolLabel).join(', ')}. Add one to use this template.`}
              </Text>
            )}
          </Stack>
        </ScrollArea.Autosize>
        <Group justify="flex-end" gap="sm" px="lgAlt">
          <Button variant="secondary" onClick={() => onCustomize(selected)} disabled={saving}>
            Customize
          </Button>
          <Button onClick={add} loading={saving} disabled={added || !fits || Boolean(existing?.managed_by)}>
            {`Add to ${scope}`}
          </Button>
        </Group>
      </Stack>
    )
  }

  return (
    <Stack gap="lg">
      <ScrollArea.Autosize mah={520} type="auto">
        <Box px="lgAlt" py={4}>
          <GuardrailGallery
            templates={SIDECAR_TEMPLATES}
            addedNames={addedNames}
            onOpen={setSelected}
            layout="dialog"
            lockedProtocols={listener ? protocols : undefined}
            preferredProtocols={protocols}
          />
        </Box>
      </ScrollArea.Autosize>
      <Group justify="flex-end" px="lgAlt">
        <Button variant="secondary" onClick={onClose}>
          Close
        </Button>
      </Group>
    </Stack>
  )
}
