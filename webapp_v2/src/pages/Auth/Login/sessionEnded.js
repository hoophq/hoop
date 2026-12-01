// An app page sends a person to /login at once, so its return address is
// seconds old. One saved longer ago is from a login the person left halfway:
// they are back for another reason, as from hoop.dev.
export const SESSION_ENDED_WINDOW_MS = 60 * 1000

// True when the person was using Hoop and was just sent here, so the login
// goes straight to the IdP. `path` is the saved return address as a path of
// this app, `savedAt` when it was saved (ms), `sessionEnded` whether it was
// saved because the gateway refused the person's token, `now` the current
// time (ms).
//
// The root counts only with sessionEnded: it is also where people from
// hoop.dev arrive with no session, and those see the login page. Another page
// of the app counts either way, as a link into Hoop opened while logged out.
export function sessionJustEnded(path, savedAt, sessionEnded, now) {
  if (!path) return false
  if (!Number.isFinite(savedAt)) return false
  const age = now - savedAt
  if (age < 0 || age >= SESSION_ENDED_WINDOW_MS) return false
  return sessionEnded || path.split(/[?#]/)[0] !== '/'
}
