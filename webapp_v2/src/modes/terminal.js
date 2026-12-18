import { useUserStore } from '@/stores/useUserStore'

export const TERMINAL_REACT_FLAG = 'experimental.terminal_react'

export const terminalReactEnabled = (state = useUserStore.getState()) =>
  Boolean(state.featureFlags?.[TERMINAL_REACT_FLAG])

export const useTerminalReactEnabled = () => useUserStore(terminalReactEnabled)
