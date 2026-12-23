import api from './api'

// /sidecars — the control plane's fleet. `create` is the only call that
// returns the token (hsc_…); it is stored hashed and never shown again.
// `version`, `last_seen_at`, `served_revision`, `applied_revision` and
// `last_outcome` are written by the sidecar's handshake and stored on the row,
// so they survive a gateway restart. Absent means the sidecar has never
// handshaken, or is too old to report that field: read it as unknown, never as
// converged. `served_revision` is the configuration the plane last answered
// with and `applied_revision` the one the sidecar says it runs; equal, with a
// healthy `last_outcome`, is the only combination that means in sync.
// `config_state` is the gateway's own reading of those (applied, applying,
// not_applied, refused, restart, unknown; absent until something was served),
// `last_error` the reason the sidecar gave for refused or restart, and
// `deprecations` the deprecated spellings the stored document still uses.
// `pages/Sidecars/status.js` renders them; nothing here re-derives them.
// `configuration` is the daemon.Config the control plane STORES for this
// sidecar and serves back on the handshake and on every poll. Creating without
// one stores an empty document. A sidecar started with a config file then
// reports it on its handshake and keeps running it: the plane stores
// `{load_from_disk: true}` and the file as `reported_configuration`. The plane
// takes the file only when an admin sends `load_from_disk: false` (PATCH).
// A sidecar too old to report still pushes its file on the first handshake
// (importLocalConfig in sidecar/daemon/controlplane.go); once the plane holds
// listeners that push is refused with a 409.
//
// Two ways to write it, and they are not interchangeable:
//
// `patch` merges the keys it sends and leaves the rest of the stored document
// alone, so it cannot clobber a configuration a sidecar imported meanwhile.
// The fleet pages use it to flip which side owns the document.
//
// `update` REPLACES the whole document. The listener editor needs that — there
// is no per-listener endpoint, so it reads the configuration, edits one element
// of `listeners`, and writes all of it back. With no ETag, two admins editing
// at once means the second write wins silently.
//
// `slackChannels` reads where the reviews of each listener are posted:
// `{ listeners: [{ name, channels }] }`. `updateSlackChannels` sets only the
// listeners in the body; the others keep their channels.
//
// `list` asks for `view=summary`: each item has only `id`, `name`, `version`,
// `last_seen_at`, `last_error`, `config_state`, `bound_rules`,
// `bound_rules_unavailable`, `configuration` and `reported_configuration`, and
// both documents keep only the keys the fleet pages read (listener names and
// protocols, the analyzer, guardrails and mask blocks with rule names and
// types, the top-level analyzer, rule_library names, load_from_disk), with
// the meaning they have in the full document. A page that reads another key
// from a list item needs it in the summary first: a new gateway migration
// replaces private.sidecar_configuration_summary; extend
// test/sidecarListSummary.test.js with it. Read and write a full document with
// `get`, never with a list item.
//
// `getOwners` reads who answers for a sidecar: `{ owners: [{ email, matched }] }`.
// `matched` is true when exactly one Hoop user has that email. `putOwners`
// replaces the whole list (an empty one removes every owner) and answers the
// same shape; 422 for an entry that is not an email, or more than 20.
export const sidecarsService = {
  list: () => api.get('/sidecars', { params: { view: 'summary' } }),
  get: (nameOrId) => api.get(`/sidecars/${encodeURIComponent(nameOrId)}`),
  create: ({ name }) => api.post('/sidecars', { name }),
  patch: (nameOrId, configuration) => api.patch(`/sidecars/${encodeURIComponent(nameOrId)}`, { configuration }),
  update: (nameOrId, configuration) => api.put(`/sidecars/${encodeURIComponent(nameOrId)}`, { configuration }),
  delete: (nameOrId) => api.delete(`/sidecars/${encodeURIComponent(nameOrId)}`),
  slackChannels: (nameOrId) => api.get(`/sidecars/${encodeURIComponent(nameOrId)}/slack-channels`),
  updateSlackChannels: (nameOrId, body) =>
    api.put(`/sidecars/${encodeURIComponent(nameOrId)}/slack-channels`, body),
  // The YAML editor (experimental.sidecar_config_editor). `getYaml` answers
  // `{ yaml, revision }`: the stored document written as YAML, and the
  // revision a save must name. `checkYaml` runs the save's checks and stores
  // nothing: `{ problems: [] }`. `putYaml` answers the sidecar as `update`
  // does; 409 with `{ message, revision }` when the document changed since
  // `revision`, 422 with `{ message, problems }` when a check refuses it, and
  // 413 for a text over 1 MiB. A gateway older than the editor answers 404.
  getYaml: (nameOrId) => api.get(`/sidecars/${encodeURIComponent(nameOrId)}/configuration/yaml`),
  checkYaml: (nameOrId, yaml, config) =>
    api.post(`/sidecars/${encodeURIComponent(nameOrId)}/configuration/check`, { yaml }, config),
  putYaml: (nameOrId, { yaml, revision }) =>
    api.put(`/sidecars/${encodeURIComponent(nameOrId)}/configuration/yaml`, { yaml, revision }),
  getOwners: (nameOrId) => api.get(`/sidecars/${encodeURIComponent(nameOrId)}/owners`),
  putOwners: (nameOrId, owners) => api.put(`/sidecars/${encodeURIComponent(nameOrId)}/owners`, { owners }),
  // A sidecar started with no token shows a code; approving it creates the
  // sidecar in this organization with the token the sidecar made for itself.
  getLogin: (code) => api.get(`/sidecars/login/${encodeURIComponent(code)}`),
  approveLogin: (code, name) => api.post(`/sidecars/login/${encodeURIComponent(code)}/approve`, { name }),
  denyLogin: (code) => api.post(`/sidecars/login/${encodeURIComponent(code)}/deny`),
}
