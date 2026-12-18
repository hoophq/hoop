import { useState } from 'react'
import { useNavigate } from 'react-router-dom'
import { Center, Stack, Title } from '@mantine/core'
import { Database, LogIn, SquarePlus } from 'lucide-react'
import ActionCard from '@/components/ActionCard'
import EmptyState from '@/layout/EmptyState'
import { useUserStore } from '@/stores/useUserStore'
import { showSnackbar } from '@/utils/snackbar'
import { useTerminalStore } from '../store'

export default function Quickstart() {
  const navigate = useNavigate()
  const isAdmin = useUserStore((s) => s.isAdmin)
  const [creating, setCreating] = useState(false)

  if (!isAdmin) {
    return (
      <EmptyState
        title="You don't have access to any resource roles"
        description="Contact your organization administrator to get access to resource roles."
      />
    )
  }

  const createDemo = async () => {
    if (creating) return
    setCreating(true)
    const result = await useTerminalStore.getState().createDemo()
    setCreating(false)
    if (result === 'no-agent') {
      showSnackbar({ level: 'error', text: 'Set up an agent before you create the demo database.' })
      navigate('/onboarding')
    }
  }

  return (
    <Center h="100%" p="xl">
      <Stack gap="md" w="100%" maw={640}>
        <Title order={2} size="lg">
          Get started
        </Title>
        <ActionCard
          icon={Database}
          title="Start with a Demo setup"
          description="Quickly add a demo PostgreSQL database to your organization"
          disabled={creating}
          onClick={createDemo}
        />
        <ActionCard
          icon={LogIn}
          title="Connect your database"
          description="Get started by creating a new resource"
          onClick={() => navigate('/resource-catalog')}
        />
        <ActionCard
          icon={SquarePlus}
          title="Connect your service"
          description="Add a remote server, rails app, nodejs or any other service"
          onClick={() => navigate('/resource-catalog')}
        />
      </Stack>
    </Center>
  )
}
