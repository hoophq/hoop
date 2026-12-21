import { prune } from './listeners'
import { CREDENTIAL_SOURCE_FIELDS } from './schema'

/**
 * The top-level `credentials` block of a sidecar's configuration: one block
 * per source a listener's pool can name. The form state is the block itself.
 */

// The block to save, or null when no source is on: an empty `credentials: {}`
// would be served to a sidecar that predates the key.
export function formToSources(form) {
  const sources = prune(form, CREDENTIAL_SOURCE_FIELDS)

  return Object.keys(sources).length ? sources : null
}

// The labels of the sources a stored block turns on.
export function sourceLabels(credentials) {
  return CREDENTIAL_SOURCE_FIELDS.filter((f) => credentials?.[f.key] != null).map((f) => f.label)
}
