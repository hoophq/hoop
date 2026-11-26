// Turns what a person types ("hoop.acme.com", "https://hoop.acme.com/login")
// into the origin of their own Hoop, or null when it is not a web address.
export function toHoopOrigin(value) {
  const trimmed = value.trim()
  if (!trimmed) return null
  const withScheme = /^https?:\/\//i.test(trimmed) ? trimmed : `https://${trimmed}`
  try {
    const url = new URL(withScheme)
    if (!url.hostname.includes('.') && url.hostname !== 'localhost') return null
    return url.origin
  } catch {
    return null
  }
}
