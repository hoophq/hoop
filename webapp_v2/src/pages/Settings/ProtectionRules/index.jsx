import { useEffect, useState } from 'react'
import { Group, Stack, Text, Title } from '@mantine/core'
import { Info } from 'lucide-react'
import Alert from '@/components/Alert'
import Button from '@/components/Button'
import PageLoader from '@/components/PageLoader'
import ProfileSelector from '@/features/ProtectionProfiles/ProfileSelector'
import { fromApiProfile, profileLabel, toApiProfile } from '@/features/ProtectionProfiles/constants'
import { protectionProfilesService } from '@/services/protectionProfiles'
import { showSnackbar } from '@/utils/snackbar'

function SettingsProtectionRules() {
  const [selected, setSelected] = useState(null)
  const [currentProfile, setCurrentProfile] = useState(null)
  const [loading, setLoading] = useState(true)
  const [saving, setSaving] = useState(false)
  const [outdated, setOutdated] = useState(false)

  const showLoader = loading

  useEffect(() => {
    protectionProfilesService
      .get()
      .then(({ profile, outdated }) => {
        setCurrentProfile(fromApiProfile(profile))
        setSelected(fromApiProfile(profile))
        setOutdated(Boolean(outdated))
      })
      .catch((err) =>
        showSnackbar({
          level: 'error',
          text: 'Failed to load protection rules',
          description: err.response?.data?.message,
        })
      )
      .finally(() => setLoading(false))
  }, [])

  // Applying the active pack again is how an org moves to the template rules.
  async function handleSave(profileToApply = selected) {
    setSaving(true)
    try {
      const { profile } = await protectionProfilesService.update({
        profile: toApiProfile(profileToApply),
        source: 'settings',
      })
      setCurrentProfile(fromApiProfile(profile))
      setSelected(fromApiProfile(profile))
      setOutdated(false)
      showSnackbar({ level: 'success', text: 'Protection rules updated.' })
    } catch (err) {
      showSnackbar({
        level: 'error',
        text: 'Failed to update protection rules',
        description: err.response?.data?.message,
      })
    } finally {
      setSaving(false)
    }
  }

  if (showLoader) return <PageLoader h={400} />

  return (
    <Stack gap={0}>
      <Group justify="space-between" align="flex-start" mb="xxxlAlt">
        <Stack gap="sm">
          <Title order={1}>Compliance Packs</Title>
          <Text size="md" c="dimmed">
            Pick how Hoop should guard everything you connect.
          </Text>
        </Stack>
        <Button loading={saving} disabled={selected === currentProfile} onClick={() => handleSave()}>
          Save
        </Button>
      </Group>

      {outdated && (
        <Alert color="indigo" variant="light" icon={<Info size={16} />} mb="xlAlt">
          <Group justify="space-between" gap="md" wrap="wrap">
            <Text size="sm" component="span">
              {`${profileLabel(currentProfile)} has new Guardrails that also run on sidecars. Update it to replace the rules it added before.`}
            </Text>
            <Button variant="secondary" size="sm" loading={saving} onClick={() => handleSave(currentProfile)}>
              Update pack
            </Button>
          </Group>
        </Alert>
      )}

      <ProfileSelector value={selected} onChange={setSelected} />
    </Stack>
  )
}

export default SettingsProtectionRules
