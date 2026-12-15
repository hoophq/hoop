import { ListCheck, ShieldCheck, TextSearch } from 'lucide-react'
import Button from '@/components/Button'
import FeatureEmptyState from '@/layout/FeatureEmptyState'
import { docsUrl } from '@/utils/docsUrl'

// DES-259: the points of the former promotion, shown in the empty state.
const VALUE_POINTS = [
  {
    icon: ListCheck,
    title: 'Automatic enforcement',
    description: 'Detect and stop risky operations in real time, with rules that match your security needs.',
  },
  {
    icon: ShieldCheck,
    title: 'Command filtering',
    description: 'Block dangerous commands before they run and prevent accidental changes or deletions.',
  },
  {
    icon: TextSearch,
    title: 'Context-aware rules',
    description: 'Match on the operation, the tables, words, patterns or sensitive data a command holds.',
  },
]

export const DLP_REQUIRED_INFO =
  'Guardrails require a DLP provider (Microsoft Presidio or Google Cloud DLP) to be enforced. Configure a DLP provider to create and manage guardrails.'

function ruleTargets(agentRules, sidecarRules) {
  if (agentRules && sidecarRules) return 'Create one for your Resource Roles or Sidecar listeners.'
  if (sidecarRules) return 'Create one for your Sidecar listeners.'
  return 'Create one for your Resource Roles.'
}

// `canCreate` is false only when every rule is an agent rule and no DLP
// provider is set: sidecars enforce guardrails without one.
export default function GuardrailsEmptyState({ agentRules, sidecarRules, canCreate, onCreate }) {
  if (!canCreate) {
    return (
      <FeatureEmptyState
        title="Guardrails are not configured yet"
        description={DLP_REQUIRED_INFO}
        points={VALUE_POINTS}
        docsUrl={docsUrl.features.guardrails}
        docsLabel="Guardrails documentation"
      />
    )
  }

  return (
    <FeatureEmptyState
      title="No Guardrails yet"
      description={ruleTargets(agentRules, sidecarRules)}
      points={VALUE_POINTS}
      action={<Button onClick={onCreate}>Create new rule</Button>}
      docsUrl={docsUrl.features.guardrails}
      docsLabel="Guardrails documentation"
    />
  )
}
