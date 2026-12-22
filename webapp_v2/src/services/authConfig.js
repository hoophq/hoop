import api from './api'

export const authConfigService = {
  get: () => api.get('/serverconfig/auth'),
  update: (payload) => api.put('/serverconfig/auth', payload),
  generateApiKey: () => api.post('/serverconfig/auth/apikey'),
}
