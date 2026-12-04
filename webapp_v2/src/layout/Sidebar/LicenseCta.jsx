import { useState } from 'react'
import { Box, Text } from '@mantine/core'
import { ArrowRight, X } from 'lucide-react'
import { Link } from 'react-router-dom'
import ActionIcon from '@/components/ActionIcon'
import Button from '@/components/Button'
import { useUserStore } from '@/stores/useUserStore'
import {
  LICENSE_CTA_DISMISSED_KEY,
  hasEnterpriseLicense,
  isLicenseCtaDismissed,
} from '@/utils/license'
import classes from './Sidebar.module.css'

const LICENSE_PAGE = '/settings/license'

// Upsell at the foot of the expanded sidebar, for an org with no enterprise
// license (/serverinfo license_info is per org). Admins only: the license page
// is admin-only. Hidden until /serverinfo loads, so a licensed org never
// flashes it. Closing it hides it for one week (isLicenseCtaDismissed).
export function LicenseCta() {
  const show = useUserStore(
    (s) => s.isAdmin && s.serverInfoLoaded && !hasEnterpriseLicense(s.licenseInfo),
  )
  const [dismissedAt, setDismissedAt] = useState(
    () => Number(localStorage.getItem(LICENSE_CTA_DISMISSED_KEY)) || null,
  )
  if (!show || isLicenseCtaDismissed(dismissedAt)) return null

  const dismiss = () => {
    const now = Date.now()
    localStorage.setItem(LICENSE_CTA_DISMISSED_KEY, String(now))
    setDismissedAt(now)
  }

  return (
    <Box className={classes.licenseCta}>
      <ActionIcon
        variant="subtle"
        color="gray"
        size="sm"
        aria-label="Hide for one week"
        onClick={dismiss}
        className={classes.licenseCtaClose}
      >
        <X size={16} aria-hidden="true" />
      </ActionIcon>
      <Text size="sm" fw={700} pr="lg">
        You are on the free plan
      </Text>
      <Text size="xs" mt="xsAlt" c="dimmed">
        Add an Enterprise license to unlock every feature.
      </Text>
      <Button
        component={Link}
        to={LICENSE_PAGE}
        size="xs"
        fullWidth
        mt="sm"
        variant="default"
        rightSection={<ArrowRight size={14} aria-hidden="true" />}
      >
        Add your license
      </Button>
    </Box>
  )
}
