import api from './api'

export const resourcesService = {
  // Paginated: { pages: { page, size, total }, data }.
  list: (params) => api.get('/resources', { params }),
  get: (name) => api.get('/resources/' + encodeURIComponent(name)),
  create: (data) => api.post('/resources', data),
  update: (name, data) => api.put('/resources/' + encodeURIComponent(name), data),
  remove: (name) => api.delete('/resources/' + encodeURIComponent(name)),
  // Role provisioning. A batch answers { results } in the order of its items.
  planBatch: (items) => api.post('/resources/plan', { items }),
  applyBatch: (items) => api.post('/resources/apply', { items }),
  plan: (name, item) => api.post(`/resources/${encodeURIComponent(name)}/plan`, item),
  apply: (name, item) => api.post(`/resources/${encodeURIComponent(name)}/apply`, item),
}
