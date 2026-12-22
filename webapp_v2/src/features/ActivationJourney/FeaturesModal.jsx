import { Stack, Text } from '@mantine/core'
import EnterpriseBanner from '@/components/EnterpriseBanner'
import Modal from '@/components/Modal'
import { useUserStore } from '@/stores/useUserStore'
import FeatureCards from './FeatureCards'
import { useFeatureCta } from './useFeatureCta'

// "See features": the three cards for the role, and the upsell on the free plan.
export default function FeaturesModal({ opened, onClose, cards, roles }) {
  const free = useUserStore((s) => s.isFreeLicense)
  const onCta = useFeatureCta('see-features-modal', roles, onClose)

  return (
    <Modal opened={opened} onClose={onClose} size={916} title="Protect your resource with our features">
      <Stack gap="lg">
        <Text size="sm" c="dimmed">
          Three controls you can add to this resource
        </Text>
        <FeatureCards cards={cards} onCta={onCta} />
        {free && <EnterpriseBanner />}
      </Stack>
    </Modal>
  )
}
