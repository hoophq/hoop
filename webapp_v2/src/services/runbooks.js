import api from './api'

export const runbooksService = {
  // { file_name, connection_name, repository?, parameters, correlation_id?,
  //   jira_fields?, cmdb_fields? } → { session_id, has_review, ... }
  exec: (payload, config) => api.post('/runbooks/exec', payload, config),
  // { repositories: [{ repository, commit, items: [{ name, ... }] }], errors: [] }
  list: (connectionName) =>
    api.get('/runbooks', {
      params: connectionName ? { connection_name: connectionName } : {},
    }),
  // 404 when the org has no configuration yet.
  getConfiguration: () => api.get('/runbooks/configurations'),
  // Replaces every repository of the org: { repositories: [...] }.
  updateConfiguration: (data) => api.put('/runbooks/configurations', data),
  listRules: () => api.get('/runbooks/rules'),
  getRule: (id) => api.get(`/runbooks/rules/${encodeURIComponent(id)}`),
  createRule: (data) => api.post('/runbooks/rules', data),
  updateRule: (id, data) => api.put(`/runbooks/rules/${encodeURIComponent(id)}`, data),
  deleteRule: (id) => api.delete(`/runbooks/rules/${encodeURIComponent(id)}`),
}
