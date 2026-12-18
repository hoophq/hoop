import { useUserStore } from '@/stores/useUserStore'

export const NEW_RUNBOOKS_RUNNER_FLAG = 'experimental.new_runbooks_runner'

export const newRunbooksRunnerEnabled = (state = useUserStore.getState()) =>
  Boolean(state.featureFlags?.[NEW_RUNBOOKS_RUNNER_FLAG])

export const useNewRunbooksRunnerEnabled = () => useUserStore(newRunbooksRunnerEnabled)
