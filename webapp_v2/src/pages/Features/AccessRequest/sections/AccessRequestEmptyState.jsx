import { ListCheck, ListTodo, Settings2 } from 'lucide-react'
import FeatureEmptyState from '@/layout/FeatureEmptyState'
import { docsUrl } from '@/utils/docsUrl'

// DES-272: the points of the former promotion, shown in the empty state.
const VALUE_POINTS = [
  {
    icon: ListTodo,
    title: 'Just-in-time access',
    description: 'Request access to a resource for a set time. Access ends when the time runs out.',
  },
  {
    icon: ListCheck,
    title: 'Multi-level approvals',
    description: 'Require one or more approver groups. A command runs only after every group approves.',
  },
  {
    icon: Settings2,
    title: 'Notifications and audit',
    description: 'Approvers get a notification in Slack and other channels. Each decision is recorded for audit.',
  },
]

export default function AccessRequestEmptyState({ createLabel, onCreate }) {
  return (
    <FeatureEmptyState
      title="No Approval rules yet"
      description="Create a rule to require an approval before access."
      points={VALUE_POINTS}
      action={{ label: createLabel, onClick: onCreate }}
      docsUrl={docsUrl.features.accessRequests}
      docsLabel="Approval rules documentation"
    />
  )
}
