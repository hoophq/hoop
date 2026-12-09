import { useEffect } from 'react'
import { useSlackConnectStore } from './store'
import { useSlackConnect } from './useSlackConnect'
import SlackConnectModal from './SlackConnectModal'

// Mounted in the gateway layout: asks once whether the user can link Slack and
// holds the one "Connect Slack" modal, opened from the user menu.
export default function SlackConnect() {
  const { user } = useSlackConnect()
  const opened = useSlackConnectStore((s) => s.modalOpened)
  const userId = user?.id
  const linked = Boolean(user?.slack_id)

  useEffect(() => {
    if (userId && !linked) useSlackConnectStore.getState().loadStatus(userId)
  }, [userId, linked])

  if (!opened) return null
  return <SlackConnectModal />
}
