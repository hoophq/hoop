import { FastForward, ListTodo, MonitorCheck } from 'lucide-react'
import FeaturePromotion from '@/components/FeaturePromotion'
import FullBleed from '@/layout/FullBleed'
import { useParallelModeStore } from './store'

// The CLJS Terminal and runner read the promotion key too.
export default function ParallelModePromotion() {
  const markPromotionSeen = useParallelModeStore((s) => s.markPromotionSeen)
  return (
    <FullBleed>
      <FeaturePromotion
        featureName="Parallel Mode"
        mode="empty-state"
        image="parallel-mode-promotion.png"
        description="Run one command or Runbook on many Resources at once."
        featureItems={[
          {
            icon: <FastForward size={20} />,
            title: 'Simplified execution flow',
            description: 'Run on many Resources at the same time, in one faster flow.',
          },
          {
            icon: <ListTodo size={20} />,
            title: 'Smarter selection and control',
            description: 'Open it from Terminal or Runbooks. Search, filter or select by Resource type.',
          },
          {
            icon: <MonitorCheck size={20} />,
            title: 'Clear visibility and feedback',
            description:
              'See each result in the Execution Summary: Success, Error or Approval Required, in one view.',
          },
        ]}
        onPrimaryClick={markPromotionSeen}
        primaryText="Get started"
      />
    </FullBleed>
  )
}
