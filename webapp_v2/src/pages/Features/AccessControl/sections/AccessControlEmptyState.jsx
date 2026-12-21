import { Text } from '@mantine/core'
import { useDisclosure } from '@mantine/hooks'
import { ListCheck, Settings2, UserRoundCheck } from 'lucide-react'
import Button from '@/components/Button'
import ConfirmDialog from '@/components/ConfirmDialog'
import FeatureEmptyState from '@/layout/FeatureEmptyState'
import { docsUrl } from '@/utils/docsUrl'

// DES-259: the points of the former promotion, shown in the empty state.
const VALUE_POINTS = [
  {
    icon: ListCheck,
    title: 'Role-based access control',
    description: 'Manage who reaches each resource with roles and user groups.',
  },
  {
    icon: Settings2,
    title: 'Resource Role permissions',
    description: 'Give each user group access to the Resource Roles it needs.',
  },
  {
    icon: UserRoundCheck,
    title: 'Identity provider groups',
    description: 'Set access with the user groups that come from your identity provider.',
  },
]

// Until the access_control plugin is active every user reaches every Resource
// Role. Activating it flips the organization to deny-by-default, so the action
// asks for a confirmation first.
function ActivateButton({ onActivate, activating }) {
  const [opened, modal] = useDisclosure(false)

  const handleConfirm = async () => {
    await onActivate()
    modal.close()
  }

  return (
    <>
      <Button onClick={modal.open}>Activate Access Control</Button>
      {/* Danger: no product path turns Access Control off again. */}
      <ConfirmDialog
        opened={opened}
        title="Activate Access Control?"
        confirmLabel="Activate Access Control"
        danger
        loading={activating}
        onConfirm={handleConfirm}
        onClose={modal.close}
      >
        <Text size="sm">
          By activating this feature users will have their accesses blocked until a
          Resource Role permission is set.
        </Text>
      </ConfirmDialog>
    </>
  )
}

export default function AccessControlEmptyState({ active, onActivate, activating, onCreate }) {
  if (!active) {
    return (
      <FeatureEmptyState
        title="Access Control is not active yet"
        description="Access Control group permissions are not enforced yet. Activate Access Control, then create a group."
        points={VALUE_POINTS}
        action={<ActivateButton onActivate={onActivate} activating={activating} />}
        docsUrl={docsUrl.features.accessControl}
        docsLabel="Access Control documentation"
      />
    )
  }

  return (
    <FeatureEmptyState
      title="No Access Control groups yet"
      description="Create a group to choose who can access each Resource Role."
      points={VALUE_POINTS}
      action={{ label: 'Create group', onClick: onCreate }}
      docsUrl={docsUrl.features.accessControl}
      docsLabel="Access Control documentation"
    />
  )
}
