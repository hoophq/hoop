import { SearchCode, ShieldCheck, Sparkles } from 'lucide-react'
import FeatureEmptyState from '@/layout/FeatureEmptyState'
import { docsUrl } from '@/utils/docsUrl'
import { TRAFFIC_SIDECAR } from '@/utils/ruleTraffic'
import { levelActionsHint } from '../helpers'

// DES-259: the banner's three points, as a plain list with no card.
function valuePoints(traffics) {
  return [
    {
      icon: SearchCode,
      title: 'Real-time risk analysis',
      description: 'Analyze commands before execution to prevent security and reliability risks.',
    },
    {
      icon: ShieldCheck,
      title: 'Configurable rules',
      description: levelActionsHint(traffics),
    },
    {
      icon: Sparkles,
      title: 'Context-aware AI decisions',
      description: 'Rate each command in its context to deliver accurate risk assessments.',
    },
  ]
}

// The docs follow the rule the admin can create.
const docsFor = (traffics) =>
  traffics.includes(TRAFFIC_SIDECAR) ? docsUrl.sidecar.aiAnalyzer : docsUrl.features.aiSessionAnalyzer

export default function AnalyzerEmptyState({ title, description, action, traffics = [] }) {
  return (
    <FeatureEmptyState
      title={title}
      description={description}
      points={valuePoints(traffics)}
      action={action}
      docsUrl={docsFor(traffics)}
      docsLabel="AI Analyzer documentation"
    />
  )
}
