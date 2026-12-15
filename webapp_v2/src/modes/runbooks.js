import { useUserStore } from '@/stores/useUserStore'

export const RUNBOOKS_REACT_FLAG = 'experimental.runbooks_react'

export const runbooksReactEnabled = (state = useUserStore.getState()) =>
  Boolean(state.featureFlags?.[RUNBOOKS_REACT_FLAG])

export const useRunbooksReactEnabled = () => useUserStore(runbooksReactEnabled)
