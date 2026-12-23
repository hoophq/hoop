import { useEffect } from 'react'
import GatewayProtectedRoute from '@/components/GatewayProtectedRoute'
import { useSessionsReactEnabled } from '@/modes/sessions'
import { clojureDispatch } from '@/utils/clojureDispatch'

function Pick({ react, cljs }) {
  const enabled = useSessionsReactEnabled()
  // The CLJS pages park on the CLJS copy of the flag, stale after an admin turns it off.
  useEffect(() => {
    if (!enabled && typeof window.hoopDispatch === 'function') clojureDispatch('gateway->get-info')
  }, [enabled])
  return enabled ? react : cljs
}

/**
 * Picks the React or the CLJS Sessions list for /sessions. Used in Router.jsx only:
 *
 *   <BySessionsFlag react={<Page><Sessions /></Page>} cljs={CatchAll} />
 *
 * The outer gate waits for the feature flags, so the CLJS list never mounts
 * for a moment before the React one. `experimental.sessions_react` is on by
 * default; an admin who turns it off gets the CLJS list and details back.
 */
export default function BySessionsFlag({ react, cljs }) {
  return (
    <GatewayProtectedRoute>
      <Pick react={react} cljs={cljs} />
    </GatewayProtectedRoute>
  )
}
