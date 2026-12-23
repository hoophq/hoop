import { useEffect, useRef } from 'react'
import { useSessionDetailsStore } from '@/stores/useSessionDetailsStore'

// Fires after the details change a session (decision, execution, kill, re-run), not on mount.
export function useSessionsChanged(onChange) {
  const revision = useSessionDetailsStore((s) => s.revision)
  const seen = useRef(revision)
  const callback = useRef(onChange)

  useEffect(() => {
    callback.current = onChange
  }, [onChange])

  useEffect(() => {
    if (seen.current === revision) return
    seen.current = revision
    callback.current()
  }, [revision])
}
