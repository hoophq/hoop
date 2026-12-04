import { useEffect } from 'react'
import { useNavigate } from 'react-router-dom'
import { Text } from '@mantine/core'
import { Info } from 'lucide-react'
import Button from '@/components/Button'
import Callout from '@/pages/Sidecars/components/Callout'
import { analyzesFromFile } from '@/pages/Sidecars/config'
import { useSidecarStore } from '@/stores/useSidecarStore'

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
  // A free organization holds one sidecar too, so no license gate here.
  useEffect(() => {
    fetchSidecars()
  }, [fetchSidecars])

  // A failed fetch leaves the list empty: the notice is a hint, and
  // Configuration › Sidecars shows the error.
  const fromFile = sidecars.filter(analyzesFromFile)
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
