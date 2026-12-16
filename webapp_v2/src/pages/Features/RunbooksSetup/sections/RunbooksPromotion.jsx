import { ListCheck, Settings2, ShieldCheck } from 'lucide-react'
import FeaturePromotion from '@/components/FeaturePromotion'

const FEATURE_ITEMS = [
  {
    icon: <ListCheck size={20} />,
    title: 'Fully automated tasks',
    description:
      'Standardize operational procedures with interactive Runbooks that guide users through complex tasks.',
  },
  {
    icon: <Settings2 size={20} />,
    title: 'Complete control',
    description: 'Create step-by-step procedures for common tasks and troubleshooting scenarios.',
  },
  {
    icon: <ShieldCheck size={20} />,
    title: 'Flexibility with high-level security',
    description: 'Maintain security while allowing teams to execute approved operations efficiently.',
  },
]

export default function RunbooksPromotion({ onConfigure }) {
  return (
    <FeaturePromotion
      featureName="Runbooks"
      mode="empty-state"
      image="runbooks-promotion.png"
      description="Automate operational tasks with version-controlled templates."
      featureItems={FEATURE_ITEMS}
      onPrimaryClick={onConfigure}
      primaryText="Configure Runbooks"
    />
  )
}
