import { useEffect } from 'react'
import { useNavigate } from 'react-router-dom'
import { Text } from '@mantine/core'
import { Info } from 'lucide-react'
import Button from '@/components/Button'
import Callout from '@/pages/Sidecars/components/Callout'
import { analyzerLabel, usesConfigFile } from '@/pages/Sidecars/config'
import { useSidecarStore } from '@/stores/useSidecarStore'
import { useUserStore } from '@/stores/useUserStore'

// DES-259: names each sidecar that runs AI Analyzer from its own config file.
// Hoop reads that file but does not manage its rules, so Rules does not list them.
function sidecarList(names) {
  if (names.length === 1) return names[0]
  return `${names.slice(0, -1).join(', ')} and ${names[names.length - 1]}`
}

export default function FileAnalyzersCallout() {
  const navigate = useNavigate()
  const sidecars = useSidecarStore((s) => s.sidecars)
  const fetchSidecars = useSidecarStore((s) => s.fetchSidecars)
  const isFreeLicense = useUserStore((s) => s.isFreeLicense)
  const serverInfoLoaded = useUserStore((s) => s.serverInfoLoaded)
  // Every sidecar route answers 403 without an Enterprise license.
  const locked = !serverInfoLoaded || isFreeLicense

  useEffect(() => {
    if (!locked) fetchSidecars()
  }, [locked, fetchSidecars])

  if (locked) return null
  const fromFile = sidecars.filter((s) => usesConfigFile(s) && analyzerLabel(s).set)
  if (fromFile.length === 0) return null

  const one = fromFile.length === 1
  return (
    <Callout
      icon={Info}
      tone="info"
      action={
        <Button
          variant="light"
          size="xs"
          flex="0 0 auto"
          onClick={() => navigate(one ? `/sidecars/${fromFile[0].id}` : '/sidecars')}
        >
          {one ? 'View sidecar' : 'View sidecars'}
        </Button>
      }
    >
      <Text size="sm">
        <Text span size="sm" fw={600}>
          {sidecarList(fromFile.map((s) => s.name))}
        </Text>
        {` ${one ? 'uses' : 'use'} AI Analyzer rules from ${one ? 'its own config file' : 'their own config files'}. They are set in that file, not in Hoop, so this list does not show them.`}
      </Text>
    </Callout>
  )
}
