import GatewayProtectedRoute from '@/components/GatewayProtectedRoute'
import { useRunbooksReactEnabled } from '@/modes/runbooks'

function Pick({ react, cljs }) {
  return useRunbooksReactEnabled() ? react : cljs
}

// The outer gate waits for the feature flags, so the CLJS runner never mounts
// for a moment before the React one.
export default function ByRunbooksFlag({ react, cljs }) {
  return (
    <GatewayProtectedRoute>
      <Pick react={react} cljs={cljs} />
    </GatewayProtectedRoute>
  )
}
