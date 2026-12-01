import { useUserStore } from '@/stores/useUserStore'
import { canConnectSlack } from './helpers'
import { useSlackConnectStore } from './store'

// What the user-menu item reads.
export function useSlackConnect() {
  const user = useUserStore((s) => s.user)
  const loadedStatus = useSlackConnectStore((s) => s.status)
  const statusUserId = useSlackConnectStore((s) => s.statusUserId)
  const openModal = useSlackConnectStore((s) => s.openModal)

  const status = statusUserId === user?.id ? loadedStatus : null
  return {
    user,
    canConnect: canConnectSlack({ user, status }),
    openModal,
  }
}
