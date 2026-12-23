import { create } from 'zustand'
import { attributesService } from '@/services/attributes'
import { machineIdentitiesService } from '@/services/machineIdentities'
import { showSnackbar } from '@/utils/snackbar'
import { LIST_PATH, rolesPath, sanitizeIdentityName } from '../helpers'

const errorText = (error) => error?.response?.data?.message

export const canSave = ({ name, connectionNames, submitting }) =>
  name !== '' && connectionNames.length > 0 && !submitting

// One store per open form; no `identityName` means it creates. `save` and
// `remove` resolve to the path to open next, or null when they failed.
export function createIdentityFormStore(identityName) {
  const isEdit = identityName !== undefined

  return create((set, get) => ({
    status: isEdit ? 'loading' : 'ready',
    submitting: false,
    attributeOptions: [],
    name: '',
    description: '',
    connectionNames: [],
    attributes: [],

    load: async () => {
      get().loadAttributes()
      if (!isEdit) return
      try {
        const { data } = await machineIdentitiesService.get(identityName)
        set({
          status: 'ready',
          name: data.name,
          description: data.description ?? '',
          connectionNames: data.connection_names ?? [],
          attributes: data.attributes ?? [],
        })
      } catch {
        set({ status: 'error' })
      }
    },

    loadAttributes: async () => {
      try {
        const rows = await attributesService.listAll()
        set({ attributeOptions: rows.map((row) => row.name) })
      } catch (error) {
        showSnackbar({ level: 'error', text: 'Failed to load Attributes.', description: errorText(error) })
      }
    },

    setName: (value) => set({ name: sanitizeIdentityName(value) }),
    setDescription: (description) => set({ description }),
    setConnectionNames: (connectionNames) => set({ connectionNames }),
    setAttributes: (attributes) => set({ attributes }),

    createAttribute: async (name) => {
      try {
        await attributesService.create({ name })
        set((state) => ({
          attributeOptions: [...state.attributeOptions, name],
          attributes: [...state.attributes, name],
        }))
        showSnackbar({ level: 'success', text: `Attribute "${name}" created.` })
      } catch (error) {
        showSnackbar({ level: 'error', text: 'Failed to create Attribute.', description: errorText(error) })
      }
    },

    save: async () => {
      if (!canSave(get())) return null
      const { name, description, connectionNames, attributes } = get()
      const payload = { name, description, connection_names: connectionNames, attributes }
      set({ submitting: true })
      try {
        if (!isEdit) {
          const { data } = await machineIdentitiesService.create(payload)
          showSnackbar({ level: 'success', text: `Machine Identity "${data.name}" created.` })
          return rolesPath(data.name)
        }
        const { data } = await machineIdentitiesService.update(identityName, payload)
        const added = data.new_credentials?.length ?? 0
        showSnackbar({
          level: 'success',
          text: `Machine Identity "${identityName}" updated.`,
          description: added > 0 ? `${added} new ${added === 1 ? 'credential' : 'credentials'} created.` : undefined,
        })
        return LIST_PATH
      } catch (error) {
        showSnackbar({
          level: 'error',
          text: `Failed to ${isEdit ? 'update' : 'create'} Machine Identity.`,
          description: errorText(error),
        })
        return null
      } finally {
        set({ submitting: false })
      }
    },

    remove: async () => {
      set({ submitting: true })
      try {
        await machineIdentitiesService.remove(identityName)
        showSnackbar({ level: 'success', text: `Machine Identity "${identityName}" deleted.` })
        return LIST_PATH
      } catch (error) {
        showSnackbar({ level: 'error', text: 'Failed to delete Machine Identity.', description: errorText(error) })
        return null
      } finally {
        set({ submitting: false })
      }
    },
  }))
}
