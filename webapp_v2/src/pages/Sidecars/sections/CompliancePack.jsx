import { useEffect, useState } from 'react'
import { Group, Stack, Text } from '@mantine/core'
import { Award } from 'lucide-react'
import Button from '@/components/Button'
import Callout from '@/components/Callout'
import Modal from '@/components/Modal'
import ProfileSelector from '@/features/ProtectionProfiles/ProfileSelector'
import { MANUAL_PROFILE, fromApiProfile, profileLabel, toApiProfile } from '@/features/ProtectionProfiles/constants'
import { protectionProfilesService } from '@/services/protectionProfiles'
import { useSidecarStore } from '@/stores/useSidecarStore'
import { showSnackbar } from '@/utils/snackbar'
import { usesConfigFile } from '../config'
import { packRuleCounts } from '../packRules'

const errorText = (error) => error?.response?.data?.message ?? error?.message

function ChoosePackModal({ opened, onClose, onApplied }) {
  const [selected, setSelected] = useState(null)
  const [saving, setSaving] = useState(false)

  const apply = async () => {
    setSaving(true)
    try {
      const { profile } = await protectionProfilesService.update({ profile: toApiProfile(selected), source: 'sidecar' })
      await onApplied()
      showSnackbar({ level: 'success', text: `${profileLabel(fromApiProfile(profile))} applied to your organization.` })
      onClose()
    } catch (error) {
      showSnackbar({ level: 'error', text: 'Failed to apply the Compliance Pack.', description: errorText(error) })
    } finally {
      setSaving(false)
    }
  }

  return (
    <Modal opened={opened} onClose={onClose} title="Choose a Compliance Pack" size="68rem" closeOnClickOutside={false}>
      <Stack gap="lg">
        <Text size="sm" c="dimmed">
          A Compliance Pack belongs to your organization. It applies to every Sidecar and Resource; you can keep one
          Sidecar out of it later.
        </Text>
        <ProfileSelector value={selected} onChange={setSelected} />
        <Group justify="flex-end" gap="sm">
          <Button variant="subtle" onClick={onClose} disabled={saving}>
            Cancel
          </Button>
          <Button onClick={apply} loading={saving} disabled={!selected || selected === MANUAL_PROFILE}>
            Apply pack
          </Button>
        </Group>
      </Stack>
    </Modal>
  )
}

/**
 * The organization's Compliance Pack, seen from one sidecar. The pack is an
 * organization setting; the sidecar follows it through the pack attribute on
 * its listeners, and an admin keeps one sidecar out by removing it.
 */
export default function CompliancePack({ sidecar, editable }) {
  const saveAttributes = useSidecarStore((s) => s.saveAttributes)
  const refreshSidecar = useSidecarStore((s) => s.refreshSidecar)
  const [pack, setPack] = useState(null)
  const [choosing, setChoosing] = useState(false)
  const [saving, setSaving] = useState(false)

  const loadPack = () =>
    protectionProfilesService
      .get()
      .then(setPack)
      .catch(() => setPack({ failed: true }))

  useEffect(() => {
    loadPack()
  }, [])

  if (!pack || pack.failed) return null

  const attributes = sidecar.attributes ?? []
  const listeners = sidecar.configuration?.listeners?.length ?? 0
  const attribute = pack.profile ? pack.attribute_name : null
  const follows = attribute != null && attributes.includes(attribute)
  const name = profileLabel(fromApiProfile(pack.profile))

  const setFollows = async (next) => {
    setSaving(true)
    const list = next ? [...attributes, attribute] : attributes.filter((a) => a !== attribute)
    const { ok, error } = await saveAttributes(sidecar.id, list)
    setSaving(false)
    if (!ok) {
      showSnackbar({ level: 'error', text: 'Failed to change the Compliance Pack.', description: errorText(error) })
      return
    }
    showSnackbar({
      level: 'success',
      text: next ? `${name} applies to "${sidecar.name}".` : `"${sidecar.name}" is out of ${name}.`,
    })
  }

  const update = async () => {
    setSaving(true)
    try {
      await protectionProfilesService.update({ profile: pack.profile, source: 'sidecar' })
      await Promise.all([loadPack(), refreshSidecar(sidecar.id)])
      showSnackbar({ level: 'success', text: `${name} updated.` })
    } catch (error) {
      showSnackbar({ level: 'error', text: 'Failed to update the Compliance Pack.', description: errorText(error) })
    } finally {
      setSaving(false)
    }
  }

  const onApplied = () => Promise.all([loadPack(), refreshSidecar(sidecar.id)])

  if (!attribute) {
    return (
      <>
        <Callout
          icon={Award}
          action={
            editable && (
              <Button variant="secondary" size="sm" onClick={() => setChoosing(true)}>
                Choose a pack
              </Button>
            )
          }
        >
          <Text size="sm" fw={600}>
            No Compliance Pack
          </Text>
          <Text size="sm" c="dimmed">
            A pack adds Guardrails, Data Masking and access rules for HIPAA, SOC 2 or general protection to your whole
            organization, this Sidecar included.
          </Text>
        </Callout>
        {editable && <ChoosePackModal opened={choosing} onClose={() => setChoosing(false)} onApplied={onApplied} />}
      </>
    )
  }

  let detail
  let action = null
  if (usesConfigFile(sidecar)) {
    detail = 'Not applied: this Sidecar runs its config file. Select Manage in Hoop to apply it.'
  } else if (follows) {
    const { runs, agentOnly, skipped } = packRuleCounts(sidecar.attribute_rules, attribute)
    detail = [
      `${runs} ${runs === 1 ? 'rule runs' : 'rules run'} on this Sidecar.`,
      agentOnly > 0 && `${agentOnly} ${agentOnly === 1 ? 'runs' : 'run'} on gateway agents only.`,
      skipped > 0 && `${skipped} cannot run here; the feature cards say why.`,
    ]
      .filter(Boolean)
      .join(' ')
    action = editable && (
      <Button variant="subtle" size="sm" loading={saving} onClick={() => setFollows(false)}>
        Do not apply to this Sidecar
      </Button>
    )
  } else if (listeners === 0) {
    detail = 'It applies when you add a listener.'
  } else {
    detail = 'This Sidecar is out of the pack.'
    action = editable && (
      <Button variant="secondary" size="sm" loading={saving} onClick={() => setFollows(true)}>
        Apply to this Sidecar
      </Button>
    )
  }

  return (
    <Callout
      icon={Award}
      tone="info"
      action={
        (action || (editable && pack.outdated)) && (
          <Group gap="xs" wrap="nowrap">
            {editable && pack.outdated && (
              <Button variant="secondary" size="sm" loading={saving} onClick={update}>
                Update pack
              </Button>
            )}
            {action}
          </Group>
        )
      }
    >
      <Text size="sm" fw={600}>
        {`${name} is set for your organization`}
      </Text>
      <Text size="sm" c="dimmed">
        {detail}
      </Text>
      {pack.outdated && (
        <Text size="sm" c="dimmed">
          {`${name} has new Guardrails that also run on Sidecars. Update it to replace the rules it added before.`}
        </Text>
      )}
    </Callout>
  )
}
