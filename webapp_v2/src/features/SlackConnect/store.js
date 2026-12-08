import { create } from 'zustand'
import { authService } from '@/services/auth'
import { usersService } from '@/services/users'
import { useAuthStore } from '@/stores/useAuthStore'
import { useUserStore } from '@/stores/useUserStore'
import { showSnackbar } from '@/utils/snackbar'
const initialState = {
  // The answer of GET /users/self/slack/link and the user it belongs to.
  status: null,
  statusUserId: null,
  modalOpened: false,
}

// A late answer for a user that signed out is dropped.
let statusRequestId = 0
let confirming = false

export const useSlackConnectStore = create((set, get) => ({
  ...initialState,

  // Once per user: the layout that asks remounts on every React <-> CLJS move.
  loadStatus: async (userId) => {
    if (!userId || get().statusUserId === userId) return
    const requestId = ++statusRequestId
    set({ status: null, statusUserId: userId })
    try {
      const { data } = await usersService.getSlackLink()
      if (requestId !== statusRequestId) return
      set({ status: { available: Boolean(data?.available), linked: Boolean(data?.linked) } })
    } catch {
      // Unknown reads as not available: no prompt, no menu item. The next load asks again.
      if (requestId === statusRequestId) set({ statusUserId: null })
    }
  },

  openModal: () => set({ modalOpened: true }),
  closeModal: () => set({ modalOpened: false }),

  // /slack/user/new saved `slackId` for `userId`. No /userinfo read: another tab can
  // hold another account's token. Ignored when this tab's user changed meanwhile.
  markLinked: (userId, slackId) => {
    const { user, setUser } = useUserStore.getState()
    if (!userId || user?.id !== userId) return
    setUser({ ...user, slack_id: slackId })
    set((state) => ({ status: { ...state.status, linked: true } }))
  },

  // The live event and the poll both land here.
  confirmLinked: async () => {
    if (confirming) return
    confirming = true
    const requestId = statusRequestId
    try {
      const userData = await authService.getCurrentUser().catch(() => null)
      if (requestId !== statusRequestId) return
      if (userData?.id) useUserStore.getState().setUser(userData)
      set((state) => ({ status: { ...state.status, linked: true }, modalOpened: false }))
      showSnackbar({ level: 'success', text: 'Slack connected.' })
    } finally {
      confirming = false
    }
  },

  reset: () => {
    statusRequestId++
    set(initialState)
  },
}))

useAuthStore.subscribe((state, prev) => {
  if (state.token !== prev.token) useSlackConnectStore.getState().reset()
})
