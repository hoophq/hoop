import { FileLock2, ListCheck, Settings2 } from 'lucide-react'
import Button from '@/components/Button'
import FeatureEmptyState from '@/layout/FeatureEmptyState'
import { docsUrl } from '@/utils/docsUrl'

// DES-259: the points of the former promotion, shown in the empty state.
const VALUE_POINTS = [
  {
    icon: ListCheck,
    title: 'Automated change management',
    description: 'Hoop opens and tracks a Jira issue for each access request, so no one writes it by hand.',
  },
  {
    icon: Settings2,
    title: 'Workflow integration',
    description: 'Link access requests to Jira projects and request types, with their context.',
  },
  {
    icon: FileLock2,
    title: 'User prompts and data collection',
    description: 'Ask users for more information during access. Map manual or automatic data to Jira fields.',
  },
]

// Templates need the org-level integration first, so without one the action
// opens the Configuration tab instead of the create form.
export default function JiraEmptyState({ integrated, onCreate, onGoConfiguration }) {
  if (!integrated) {
    return (
      <FeatureEmptyState
        title="No Jira integration yet"
        description="Configure your Jira instance to start creating Jira Templates."
        points={VALUE_POINTS}
        action={<Button onClick={onGoConfiguration}>Configure Jira integration</Button>}
        docsUrl={docsUrl.integrations.jira}
        docsLabel="Jira Templates documentation"
      />
    )
  }

  return (
    <FeatureEmptyState
      title="No Jira Templates yet"
      description="Create a template to set the fields of the Jira issues Hoop opens."
      points={VALUE_POINTS}
      action={<Button onClick={onCreate}>Create Jira template</Button>}
      docsUrl={docsUrl.integrations.jira}
      docsLabel="Jira Templates documentation"
    />
  )
}
