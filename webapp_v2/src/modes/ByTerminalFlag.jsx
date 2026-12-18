import GatewayProtectedRoute from '@/components/GatewayProtectedRoute'
import { useTerminalReactEnabled } from '@/modes/terminal'

function Pick({ react, cljs }) {
  return useTerminalReactEnabled() ? react : cljs
}

// The outer gate waits for the feature flags, so the CLJS Terminal never mounts
// for a moment before the React one.
export default function ByTerminalFlag({ react, cljs }) {
  return (
    <GatewayProtectedRoute>
      <Pick react={react} cljs={cljs} />
    </GatewayProtectedRoute>
  )
}
