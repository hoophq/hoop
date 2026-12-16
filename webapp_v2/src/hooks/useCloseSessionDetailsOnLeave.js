import { useEffect } from 'react'
import { useSessionDetailsStore } from '@/stores/useSessionDetailsStore'

// The details modal lives in the layout, so it outlives the page that opened it.
export function useCloseSessionDetailsOnLeave() {
  useEffect(
    () => () => {
      const details = useSessionDetailsStore.getState()
      if (details.opened) details.reset()
    },
    [],
  )
}
