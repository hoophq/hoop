import { Navigate } from 'react-router-dom'
import GatewayProtectedRoute from '@/components/GatewayProtectedRoute'
import ClojureApp from '@/components/ClojureApp'
import GatewayLayout from '@/layout/GatewayLayout'
import GatewayPage from '@/layout/GatewayPage'

/**
 * The route wrappers Router.jsx reads.
 *
 * `Page` is the shell of a React page (layout/GatewayPage). `Guard` is a React
 * route without the shell (onboarding). `CatchAll` is the ClojureScript leaf;
 * this file is the only place that mounts ClojureApp.
 */
const cljs = (
  <GatewayProtectedRoute>
    <GatewayLayout>
      <ClojureApp />
    </GatewayLayout>
  </GatewayProtectedRoute>
)

export default {
  Page: GatewayPage,
  Guard: GatewayProtectedRoute,
  // '/' is the terminal.
  Home: (
    <GatewayProtectedRoute>
      <Navigate to="/client" replace />
    </GatewayProtectedRoute>
  ),
  CatchAll: cljs,
}
