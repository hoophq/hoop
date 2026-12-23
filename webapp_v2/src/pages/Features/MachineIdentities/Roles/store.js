import { create } from 'zustand'
import { attributesService } from '@/services/attributes'
import { machineIdentitiesService } from '@/services/machineIdentities'
import { showSnackbar } from '@/utils/snackbar'
import { attributesByRole } from '../helpers'

// One store per open page, not a global one: it holds plaintext secrets, which
// must go away with the page.
export function createIdentityRolesStore(identityName) {
  return create((set) => ({
    status: 'loading',
    description: '',
    credentials: [],
    roleAttributes: new Map(),
    rotating: false,

    load: async () => {
      const [identity, credentials, attributes] = await Promise.allSettled([
        machineIdentitiesService.get(identityName),
        machineIdentitiesService.listCredentials(identityName),
        attributesService.listAll(),
      ])
      if (identity.status === 'rejected' || credentials.status === 'rejected') {
        set({ status: 'error' })
        return
      }
      if (attributes.status === 'rejected') {
        showSnackbar({
          level: 'error',
          text: 'Failed to load Attributes.',
          description: attributes.reason?.response?.data?.message,
        })
      }
      set({
        status: 'ready',
        description: identity.value.data.description ?? '',
        credentials: credentials.value.data ?? [],
        roleAttributes: attributes.status === 'fulfilled' ? attributesByRole(attributes.value) : new Map(),
      })
    },

    rotate: async (connectionName) => {
      set({ rotating: true })
      try {
        const { data } = await machineIdentitiesService.rotateCredential(identityName, connectionName)
        set((state) => ({
          credentials: state.credentials.map((credential) =>
            credential.connection_name === connectionName ? data : credential,
          ),
        }))
        showSnackbar({ level: 'success', text: `Credentials for "${connectionName}" rotated.` })
      } catch (error) {
        showSnackbar({
          level: 'error',
          text: 'Failed to rotate credentials.',
          description: error?.response?.data?.message,
        })
        // The gateway revokes the old credential before it creates the new one.
        const current = await machineIdentitiesService.listCredentials(identityName).catch(() => null)
        if (current) set({ credentials: current.data ?? [] })
      } finally {
        set({ rotating: false })
      }
    },
  }))
}
