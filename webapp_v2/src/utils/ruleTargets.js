// What a template gallery's Customize carries to the form in the URL: the
// Resource Roles in `connections=`, and the listeners as JSON in `targets=`,
// since a listener name may hold any character.
export const encodeTargets = (targets) =>
  JSON.stringify(targets.map((t) => ({ sidecar_id: t.sidecar_id, listener_name: t.listener_name })))

export function decodeTargets(raw) {
  if (!raw) return []
  try {
    const parsed = JSON.parse(raw)
    if (!Array.isArray(parsed)) return []
    return parsed
      .filter((t) => t && typeof t.sidecar_id === 'string' && t.sidecar_id && typeof t.listener_name === 'string' && t.listener_name)
      .map((t) => ({ sidecar_id: t.sidecar_id, listener_name: t.listener_name }))
  } catch {
    return []
  }
}

export function templateFormParams(template, { targets = [], connectionIds = [] }) {
  const params = new URLSearchParams({ template: template.id })
  if (targets.length > 0) params.set('targets', encodeTargets(targets))
  if (connectionIds.length > 0) params.set('connections', connectionIds.join(','))
  return params
}
