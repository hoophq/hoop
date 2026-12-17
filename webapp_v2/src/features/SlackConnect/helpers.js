// How often the modal asks the gateway while a code is out: the live event is best effort.
export const LINK_POLL_MS = 10000

// True when this user can link a Slack user now: the user-menu item follows it.
// `status` is the answer of GET /users/self/slack/link, null until it arrives.
export function canConnectSlack({ user, status }) {
  if (!user?.id) return false
  if (user.slack_id || status?.linked) return false
  return status?.available === true
}

// "10:10 AM" in the browser's time zone.
export function formatExpiry(expiresAt) {
  const date = new Date(expiresAt)
  if (Number.isNaN(date.getTime())) return ''
  return date.toLocaleTimeString('en-US', { hour: 'numeric', minute: '2-digit' })
}
