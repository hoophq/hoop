import { isValidElement } from 'react'
import { Group, Stack, Text, Title } from '@mantine/core'
import Button from '@/components/Button'
import DocsBtnCallOut from '@/components/DocsBtnCallOut'

// The empty state of a feature that has no data yet (DES-259). It replaces the
// full-page FeaturePromotion: the page header stays above it, and the
// promotion's three points become a plain list with no card.
//
// `points` is [{ icon, title, description }], `icon` a lucide component.
// `action` is { label, onClick, disabled }, drawn as a square primary Button,
// or an element (a create menu: NewRuleButton with `pill={false}`). Both
// buttons are square and 40px: the docs button takes `md`, not its usual sm.
export default function FeatureEmptyState({
  title,
  description,
  points = [],
  action,
  docsUrl,
  docsLabel,
}) {
  const actionNode = isValidElement(action)
    ? action
    : action && (
        <Button onClick={action.onClick} disabled={action.disabled}>
          {action.label}
        </Button>
      )
  const docs = docsUrl && docsLabel

  return (
    // Spacing of design ref B (DES-259): 16 between blocks, 20 between points.
    <Stack gap="mdAlt" pt="lgAlt">
      <Title order={2}>{title}</Title>
      {description && <Text c="dimmed">{description}</Text>}

      {points.length > 0 && (
        // Indigo icons, as in the design ref: a design call that breaks the
        // hoop-ui "indigo is the action" rule (DES-259).
        // A ul/li, so a screen reader announces a list of N points. The li are
        // flex, so they draw no bullet.
        <Stack component="ul" gap="lg" py="smAlt" px={0} my={0}>
          {points.map(({ icon: Icon, title: pointTitle, description: pointText }) => (
            <Group component="li" key={pointTitle} gap="mdAlt" align="flex-start" wrap="nowrap">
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

      {(actionNode || docs) && (
        <Group gap="lgAlt" pt="smAlt">
          {actionNode}
          {docs && <DocsBtnCallOut href={docsUrl} text={docsLabel} size="md" />}
        </Group>
      )}
    </Stack>
  )
}
