import { Combine, FolderLock, SlidersHorizontal } from 'lucide-react'
import FeatureEmptyState from '@/layout/FeatureEmptyState'
import { docsUrl } from '@/utils/docsUrl'
import { RULE_DRIVEN_PROVIDERS } from '../helpers'

// DES-259: the points of the former promotion, shown in the empty state.
const VALUE_POINTS = [
  {
    icon: FolderLock,
    title: 'No configuration required',
    description: 'Sensitive data is masked in the data stream of every resource a rule covers.',
  },
  {
    icon: Combine,
    title: 'Real-time protection',
    description: 'Configured columns and detected values are masked as results stream through the Resource Roles or Sidecar listeners a rule covers.',
  },
  {
    icon: SlidersHorizontal,
    title: 'Customizable setup',
    description: 'Add or remove fields to fit the masking to your needs.',
  },
]

const DEPRECATED_GCP_INFO =
  'Your organization has a deprecated Google Cloud DLP configuration. Check our Microsoft Presidio documentation to enable an upgraded version of Data Masking setup in your environment.'

function ruleTargets(agentRules, sidecarRules) {
  if (agentRules && sidecarRules) return 'Create one for your Resource Roles or Sidecar listeners.'
  if (sidecarRules) return 'Create one for your Sidecar listeners.'
  return 'Create one for your Resource Roles.'
}

// Sidecars mask in process and need no DLP provider. Agent rules are driven by
// the server's `redact_provider`: mspresidio and alcatraz take rules; gcp is
// deprecated and unset has no provider, so neither offers a create path.
export default function DataMaskingEmptyState({ agentRules, sidecarRules, redactProvider, onCreate }) {
  const canCreate = sidecarRules || RULE_DRIVEN_PROVIDERS.includes(redactProvider)
  const docs = sidecarRules ? docsUrl.sidecar.dataMasking : docsUrl.features.aiDatamasking

  if (!canCreate) {
    return (
      <FeatureEmptyState
        title="Data Masking is not configured yet"
        description={
          redactProvider === 'gcp'
            ? DEPRECATED_GCP_INFO
            : 'Masking rules for agent resources need a DLP provider. Configure one, then create your first rule.'
        }
        points={VALUE_POINTS}
        docsUrl={docs}
        docsLabel="Data Masking documentation"
      />
    )
  }

  return (
    <FeatureEmptyState
      title="No Data Masking rules yet"
      description={ruleTargets(agentRules, sidecarRules)}
      points={VALUE_POINTS}
      action={{ label: 'Create new rule', onClick: onCreate }}
      docsUrl={docs}
      docsLabel="Data Masking documentation"
    />
  )
}
