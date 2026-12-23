import api from './api'

const path = (name) => `/machineidentities/${encodeURIComponent(name)}`

export const machineIdentitiesService = {
  list: () => api.get('/machineidentities'),
  get: (name) => api.get(path(name)),
  create: (data) => api.post('/machineidentities', data),
  update: (name, data) => api.put(path(name), data),
  remove: (name) => api.delete(path(name)),
  listCredentials: (name) => api.get(`${path(name)}/credentials`),
  rotateCredential: (name, connectionName) =>
    api.post(`${path(name)}/credentials/${encodeURIComponent(connectionName)}/rotate`),
}
