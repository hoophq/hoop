import { Group, Stack, Text, Title } from '@mantine/core'
import DocsBtnCallOut from '@/components/DocsBtnCallOut'

// The empty state of a feature that has no data yet (DES-259). It replaces the
// full-page FeaturePromotion: the page header stays above it, and the
// promotion's three points become a plain list with no card.
//
// `points` is [{ icon, title, description }], `icon` a lucide component.
// `action` is an element (a Button or a create menu), so a page keeps one
// filled button per view.
export default function FeatureEmptyState({
  title,
  description,
  points = [],
  action,
  docsUrl,
  docsLabel,
  children,
}) {
  return (
    // Spacing of design ref B (DES-259): 16 between blocks, 20 between points.
    <Stack gap="mdAlt" pt="lgAlt">
      <Title order={2}>{title}</Title>
      {description && <Text c="dimmed">{description}</Text>}

      {points.length > 0 && (
        // Indigo icons, as in the design ref: a design call that breaks the
        // hoop-ui "indigo is the action" rule (DES-259).
        <Stack gap="lg" py="smAlt">
          {points.map(({ icon: Icon, title: pointTitle, description: pointText }) => (
            <Group key={pointTitle} gap="mdAlt" align="flex-start" wrap="nowrap">
              <Text c="indigo" lh={0} pt={2}>
                <Icon size={20} aria-hidden="true" />
              </Text>
              <Stack gap={2}>
                <Title order={3} size="h5" fw={600}>
                  {pointTitle}
                </Title>
                <Text size="sm" c="dimmed">
                  {pointText}
                </Text>
              </Stack>
            </Group>
          ))}
        </Stack>
      )}

      {children}

      {(action || (docsUrl && docsLabel)) && (
        <Group gap="lgAlt" pt="smAlt">
          {action}
          {docsUrl && docsLabel && <DocsBtnCallOut href={docsUrl} text={docsLabel} />}
        </Group>
      )}
    </Stack>
  )
}
