// An app page sends a person whose session ended to /login at once, so its
// return address is seconds old. One saved longer ago is from a login the
// person left halfway: they are back for another reason, as from hoop.dev.
export const SESSION_ENDED_WINDOW_MS = 60 * 1000

// True when the person was using a page of the app (not its root, where
// people from hoop.dev arrive) and was just sent here because their session
// ended. `path` is the saved return address as a path of this app, `savedAt`
// when it was saved (ms), `now` the current time (ms).
export function sessionJustEnded(path, savedAt, now) {
  if (!path || path.split(/[?#]/)[0] === '/') return false
  if (!Number.isFinite(savedAt)) return false
  const age = now - savedAt
  return age >= 0 && age < SESSION_ENDED_WINDOW_MS
}
