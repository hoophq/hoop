import { useUserStore } from '@/stores/useUserStore'

export const NEW_WEB_TERMINAL_FLAG = 'experimental.new_web_terminal'

export const newWebTerminalEnabled = (state = useUserStore.getState()) =>
  Boolean(state.featureFlags?.[NEW_WEB_TERMINAL_FLAG])

export const useNewWebTerminalEnabled = () => useUserStore(newWebTerminalEnabled)
