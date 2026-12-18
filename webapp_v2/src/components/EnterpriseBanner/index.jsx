import { Box, Group, Stack, Text } from '@mantine/core'
import Button from '@/components/Button'
import { useUserStore } from '@/stores/useUserStore'
import classes from './EnterpriseBanner.module.css'

const SALES_URL = 'https://hoop.dev/meet'
const INTERCOM_MESSAGE = 'I want to upgrade my current plan'

const DEFAULT_TITLE = 'Unlock all protection controls'
const DEFAULT_SUBTITLE =
  'Unlock unlimited Guardrails, Masking Rules, AI Analyzer, and more.'

/**
 * Dark enterprise upsell banner pinned to feature pages for free-plan users.
 * React counterpart of the CLJS activation-journey enterprise banner
 * (webapp/src/webapp/features/activation_journey/views/enterprise_banner.cljs)
 * so both stacks render the same visual.
 *
 * The default action, "Talk to Sales", mirrors FreeLicenseCallout: it opens
 * Intercom when analytics tracking is enabled, otherwise hoop.dev/meet in a
 * new tab. `primary` and `secondary` ({ label, onClick }) replace it; `flat`
 * squares the corners for a banner glued to another surface.
 */
export default function EnterpriseBanner({
  title = DEFAULT_TITLE,
  subtitle = DEFAULT_SUBTITLE,
  badgeLabel = 'Enterprise',
  primary,
  secondary,
  flat = false,
}) {
  const showIntercomMessage = useUserStore((state) => state.showIntercomMessage)

  const handleTalkToSales = () => {
    if (showIntercomMessage(INTERCOM_MESSAGE)) return
    window.open(SALES_URL, '_blank', 'noopener,noreferrer')
  }
  const action = primary ?? { label: 'Talk to Sales', onClick: handleTalkToSales }

  return (
    <Box className={classes.root} data-flat={flat || undefined}>
      <Group justify="space-between" align="center" gap="md" wrap="nowrap">
        <Stack gap="xsAlt">
          <Group gap="xs" align="center">
            <Text size="sm" fw={700} className={classes.title} component="span">
              {title}
            </Text>
            <span className={classes.badge}>{badgeLabel}</span>
          </Group>
          <Text size="xs" className={classes.subtitle}>
            {subtitle}
          </Text>
        </Stack>
        <Group gap="xs" wrap="nowrap" className={classes.actions}>
          {secondary && (
            <Button className={classes.secondary} onClick={secondary.onClick}>
              {secondary.label}
            </Button>
          )}
          <Button className={classes.action} onClick={action.onClick}>
            {action.label}
          </Button>
        </Group>
      </Group>
    </Box>
  )
}
