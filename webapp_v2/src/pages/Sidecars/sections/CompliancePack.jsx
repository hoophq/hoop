import { useEffect, useState } from 'react'
import { Group, Stack, Text } from '@mantine/core'
import { ArrowRight, Award } from 'lucide-react'
import { useNavigate } from 'react-router-dom'
import Button from '@/components/Button'
import Callout from '@/components/Callout'
import ConfirmDialog from '@/components/ConfirmDialog'
import Modal from '@/components/Modal'
import Switch from '@/components/Switch'
import ProfileSelector from '@/features/ProtectionProfiles/ProfileSelector'
import { MANUAL_PROFILE, fromApiProfile, profileLabel, toApiProfile } from '@/features/ProtectionProfiles/constants'
import { protectionProfilesService } from '@/services/protectionProfiles'
import { useSidecarStore } from '@/stores/useSidecarStore'
import { showSnackbar } from '@/utils/snackbar'
import { usesConfigFile } from '../config'
import { attributesKnown, packRuleCounts } from '../packRules'

const errorText = (error) => error?.response?.data?.message ?? error?.message

const ORG_SCOPE = 'It applies to every Resource and every Sidecar in your organization, not only to this Sidecar.'

// Pick a pack, then confirm it: the choice changes the whole organization.
function ChoosePackModal({ opened, current, onClose, onApplied }) {
  const [selected, setSelected] = useState(current)
  const [confirming, setConfirming] = useState(false)
  const [saving, setSaving] = useState(false)
  const label = selected ? profileLabel(selected) : ''

  const apply = async () => {
    setSaving(true)
    let profile
    try {
      ;({ profile } = await protectionProfilesService.update({ profile: toApiProfile(selected), source: 'sidecar' }))
    } catch (error) {
      showSnackbar({ level: 'error', text: 'Failed to apply the Compliance Pack.', description: errorText(error) })
      setSaving(false)
      return
    }
    // The pack is set from here on; a failed reload is not a failed apply.
    showSnackbar({ level: 'success', text: `${profileLabel(fromApiProfile(profile))} applies to your organization.` })
    setSaving(false)
    setConfirming(false)
    onClose()
    await onApplied()
  }

  return (
    <>
      <Modal
        opened={opened && !confirming}
        onClose={onClose}
        title="Choose a Compliance Pack"
        size="68rem"
        closeOnClickOutside={false}
      >
        <Stack gap="lg">
          <Text size="sm" c="dimmed">
            {`A Compliance Pack is an organization setting. ${ORG_SCOPE}`}
          </Text>
          <ProfileSelector value={selected} onChange={setSelected} />
          <Group justify="flex-end" gap="sm">
            <Button variant="subtle" onClick={onClose}>
              Cancel
            </Button>
            <Button
              onClick={() => setConfirming(true)}
              disabled={!selected || selected === MANUAL_PROFILE || selected === current}
            >
              Apply pack
            </Button>
          </Group>
        </Stack>
      </Modal>
      <ConfirmDialog
        opened={opened && confirming}
        title={`Apply ${label} to your organization?`}
        confirmLabel="Apply to organization"
        loading={saving}
        onConfirm={apply}
        onClose={() => setConfirming(false)}
      >
        <Text size="sm">{`${label} adds its Guardrails, Data Masking and access rules to your organization. ${ORG_SCOPE}`}</Text>
        {current && <Text size="sm">{`It replaces ${profileLabel(current)}.`}</Text>}
        <Text size="sm">Sidecars get the rules at their next check-in.</Text>
      </ConfirmDialog>
    </>
  )
}

// What the switch says about this Sidecar, and whether it can change.
// Unknown is its own state: an unread Sidecar is not an opted-out one.
function sidecarState({ sidecar, attribute, outdated }) {
  if (!attributesKnown(sidecar)) {
    return {
      checked: false,
      unknown: true,
      locked: 'Hoop could not read whether this Sidecar follows the pack. Reload the page.',
    }
  }
  const follows = sidecar.attributes.includes(attribute)
  const listeners = sidecar.configuration?.listeners?.length ?? 0
  // A Sidecar on its config file carries the pack once Hoop holds its
  // listeners: each new listener gets the organization's pack.
  if (usesConfigFile(sidecar)) {
    return {
      checked: listeners > 0 ? follows : true,
      locked: 'This Sidecar runs its config file. The pack applies when you select Manage in Hoop.',
    }
  }
  if (listeners === 0) return { checked: true, locked: 'It applies to this Sidecar when you add a listener.' }
  if (outdated) return { checked: follows, locked: 'Update the pack before you change this.' }
  return { checked: follows, locked: null }
}

function ruleSummary(sidecar, attribute) {
  const counts = packRuleCounts(sidecar.attribute_rules, attribute)
  if (!counts) return null
  return [
    `${counts.runs} ${counts.runs === 1 ? 'rule runs' : 'rules run'} on this Sidecar.`,
    counts.otherProtocol > 0 &&
      `${counts.otherProtocol} ${counts.otherProtocol === 1 ? 'is' : 'are'} for protocols this Sidecar does not serve.`,
    counts.gatewayOnly > 0 &&
      `${counts.gatewayOnly} ${counts.gatewayOnly === 1 ? 'applies' : 'apply'} to gateway connections only.`,
    counts.skipped > 0 && `${counts.skipped} cannot run here; the feature cards say why.`,
  ]
    .filter(Boolean)
    .join(' ')
}

/**
 * The organization's Compliance Pack, shown beside one Sidecar. The pack is an
 * organization setting, so this sits outside the Sidecar's card. The Sidecar
 * follows the pack through the pack attribute on its listeners; the switch
 * takes this one Sidecar out of the pack, or puts it back.
 */
export default function CompliancePack({ sidecar, editable }) {
  const saveAttributes = useSidecarStore((s) => s.saveAttributes)
  const refreshSidecar = useSidecarStore((s) => s.refreshSidecar)
  const navigate = useNavigate()
  const [pack, setPack] = useState(null)
  const [choosing, setChoosing] = useState(false)
  const [updating, setUpdating] = useState(false)
  const [saving, setSaving] = useState(false)

  // Throws on a failed read, so a reload keeps the last pack it read.
  const loadPack = () => protectionProfilesService.get().then(setPack)

  useEffect(() => {
    loadPack().catch(() => setPack((last) => last ?? { failed: true }))
  }, [])

  if (!pack || pack.failed) return null

  // A reload after a write that took effect: report what could not be read
  // again, and never repeat the write.
  const reload = async () => {
    try {
      await Promise.all([loadPack(), refreshSidecar(sidecar.id)])
    } catch (error) {
      showSnackbar({
        level: 'error',
        text: 'Saved, but the page could not be read again. Reload the page.',
        description: errorText(error),
      })
    }
  }

  const current = pack.profile ? fromApiProfile(pack.profile) : null
  const attribute = current ? pack.attribute_name : null
  const name = current ? profileLabel(current) : ''

  // The quick start for an organization with no pack. With a pack, Change
  // pack goes to the Compliance Packs page. Keyed by opened, so each open
  // starts clean.
  const chooser = editable && (
    <ChoosePackModal
      key={String(choosing)}
      opened={choosing}
      current={current}
      onClose={() => setChoosing(false)}
      onApplied={reload}
    />
  )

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
            No Compliance Pack for your organization
          </Text>
          <Text size="sm" c="dimmed">
            A pack adds Guardrails, Data Masking and access rules for HIPAA, SOC 2 or general protection to every
            Resource and Sidecar in your organization.
          </Text>
        </Callout>
        {chooser}
      </>
    )
  }

  const state = sidecarState({ sidecar, attribute, outdated: pack.outdated })
  const summary = state.checked && !state.locked ? ruleSummary(sidecar, attribute) : null

  const setFollows = async (next) => {
    setSaving(true)
    const list = next ? [...sidecar.attributes, attribute] : sidecar.attributes.filter((a) => a !== attribute)
    const { ok, error } = await saveAttributes(sidecar.id, list)
    setSaving(false)
    if (!ok) {
      showSnackbar({ level: 'error', text: 'Failed to change this Sidecar.', description: errorText(error) })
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
    } catch (error) {
      showSnackbar({ level: 'error', text: 'Failed to update the Compliance Pack.', description: errorText(error) })
      setSaving(false)
      return
    }
    showSnackbar({ level: 'success', text: `${name} updated for your organization.` })
    setUpdating(false)
    await reload()
    setSaving(false)
  }

  return (
    <>
      <Callout
        icon={Award}
        tone="info"
        action={
          editable && (
            <Group gap="xs" wrap="nowrap">
              {pack.outdated && (
                <Button variant="secondary" size="sm" onClick={() => setUpdating(true)}>
                  Update pack
                </Button>
              )}
              <Button
                variant="subtle"
                size="sm"
                rightSection={<ArrowRight size={16} />}
                onClick={() => navigate('/compliance-packs')}
              >
                Manage Compliance Packs
              </Button>
            </Group>
          )
        }
      >
        <Stack gap="sm">
          <Stack gap={2}>
            <Text size="sm" fw={600}>
              {`${name} applies to your whole organization`}
            </Text>
            <Text size="sm" c="dimmed">
              {state.unknown
                ? 'Every Resource and every Sidecar follows it.'
                : state.checked
                  ? 'Every Resource and every Sidecar follows it, this Sidecar included.'
                  : 'Every Resource and every Sidecar follows it, except this Sidecar.'}
            </Text>
            {pack.outdated && (
              <Text size="sm" c="dimmed">
                {`${name} has changed since you applied it. Update it to get its current rules.`}
              </Text>
            )}
          </Stack>
          <Switch
            label="Apply to this Sidecar"
            description={state.locked ?? summary ?? (state.checked ? null : 'This Sidecar is out of the pack.')}
            checked={state.checked}
            disabled={!editable || saving || Boolean(state.locked)}
            onChange={(e) => setFollows(e.currentTarget.checked)}
          />
        </Stack>
      </Callout>
      <ConfirmDialog
        opened={updating}
        title={`Update ${name} for your organization?`}
        confirmLabel="Update for organization"
        loading={saving}
        onConfirm={update}
        onClose={() => setUpdating(false)}
      >
        <Text size="sm">{`${name} gets its current rules. ${ORG_SCOPE}`}</Text>
      </ConfirmDialog>
    </>
  )
}
