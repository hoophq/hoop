import { useState, useEffect, useRef } from 'react'
import { useNavigate } from 'react-router-dom'
import { Paper, Title, Text, Anchor, Stack, Center, Box } from '@mantine/core'
import PasswordInput from '@/components/PasswordInput'
import TextInput from '@/components/TextInput'
import Button from '@/components/Button'
import Alert from '@/components/Alert'
import { useAuthStore } from '@/stores/useAuthStore'
import { authService } from '@/services/auth'
import AuthPageLoader from '@/components/AuthPageLoader'
import { POST_LOGIN_PATH } from '@/modes'
import { samePagePath } from '@/utils/redirect'
import MultiTenantLogin from './sections/MultiTenantLogin'
import { sessionJustEnded } from './sessionEnded'

const LOGIN_ERROR_MESSAGES = {
  slack_not_configured: 'You must configure your Slack with Hoop',
  code_exchange_failure:
    'Failed to sign in. Try again. If the error continues, talk to your account administrator.',
  unexpected_error:
    'Failed to sign in. Try again. If the error continues, talk to your account administrator.',
  pending_review: 'The organization administrator must approve your access first',
  unregistered:
    'Your user is not registered. Try to signup or talk to the account administrator',
}

// Sign up exists on OIDC only. "idp" is the older name of OIDC that the
// gateway still accepts and reports as is: use.hoop.dev runs with it.
const SIGNUP_AUTH_METHODS = ['oidc', 'idp']

// The size of private.login.redirect, where the gateway keeps the callback.
const LOGIN_REDIRECT_MAX = 255

// True when the person was using a page of Hoop and their session just
// ended, so the login goes straight to the IdP.
function cameFromEndedSession() {
  const store = useAuthStore.getState()
  return sessionJustEnded(
    samePagePath(store.peekRedirectUrl()),
    store.redirectSavedAt(),
    store.redirectAfterSessionEnded(),
    Date.now()
  )
}

function getLoginErrorMessage(error) {
  return LOGIN_ERROR_MESSAGES[error] || error
}

function AuthCard({ children }) {
  return (
    <Center mih="100vh" bg="var(--hoop-surface-muted)">
      <Box w="90%" maw={400}>
        <Paper withBorder p={40}>
          <Box
            component="img"
            src="/images/hoop-branding/SVG/hoop-symbol_black.svg"
            alt="hoop"
            w={48}
            display="block"
            mx="auto"
            mb={24}
          />
          {children}
        </Paper>
      </Box>
    </Center>
  )
}

function Login() {
  const navigate = useNavigate()
  const { setToken, getAndClearRedirectUrl, isAuthenticated } = useAuthStore()

  const [email, setEmail] = useState('')
  const [password, setPassword] = useState('')
  const [loading, setLoading] = useState(false)
  const [error, setError] = useState(null)
  const [authMethod, setAuthMethod] = useState(null)
  const [loadingAuthMethod, setLoadingAuthMethod] = useState(true)
  // use.hoop.dev shows its own login page before the IdP. A person sent
  // here from a page of the app (an expired session) goes straight on.
  const [multiTenantPage, setMultiTenantPage] = useState(false)
  const [signupLoading, setSignupLoading] = useState(false)
  // A failed sign-in comes back with login_error. Do not go to the IdP again:
  // its session is still active, so it fails again in a loop.
  const loginErrorOnLoad = useRef(localStorage.getItem('login_error'))

  useEffect(() => {
    if (isAuthenticated) {
      const redirectUrl = getAndClearRedirectUrl()
      if (redirectUrl) {
        window.location.href = redirectUrl
      } else {
        navigate(POST_LOGIN_PATH)
      }
    }
  }, [isAuthenticated, navigate, getAndClearRedirectUrl])

  useEffect(() => {
    const loginError = localStorage.getItem('login_error')
    if (loginError) {
      setError(getLoginErrorMessage(loginError))
      localStorage.removeItem('login_error')
    }
  }, [])

  useEffect(() => {
    if (isAuthenticated) return

    const fetchAuthMethod = async () => {
      try {
        const serverInfo = await authService.getPublicServerInfo()
        const method = serverInfo.auth_method || 'local'

        if (serverInfo.setup_required && method !== 'oidc') {
          navigate('/setup', { replace: true })
          return
        }

        setAuthMethod(method)

        const showMultiTenantPage =
          method !== 'local' &&
          serverInfo.tenancy_type === 'multitenant' &&
          !cameFromEndedSession()
        setMultiTenantPage(showMultiTenantPage)

        // A return address left by a login the person did not finish is not
        // where they want to go now. After a failed sign-in it still is.
        if (showMultiTenantPage && !loginErrorOnLoad.current) {
          useAuthStore.getState().getAndClearRedirectUrl()
        }

        if (method !== 'local' && !loginErrorOnLoad.current && !showMultiTenantPage) {
          redirectToIdp(method)
        }
      } catch (err) {
        console.error('Failed to fetch server info:', err)
        setAuthMethod('local')
      } finally {
        setLoadingAuthMethod(false)
      }
    }

    fetchAuthMethod()
  }, [isAuthenticated])

  const redirectToIdp = async (method, options = {}) => {
    setLoading(true)
    try {
      // The page to return to rides the login itself, as ?next=: the IdP
      // sends the browser back to this exact URL, so no storage, tab or
      // other page can lose or replace it on the way.
      // The gateway stores the callback in a 255-character column
      // (private.login.redirect): a longer one fails the login, so a long
      // page returns through the saved URL alone.
      const next = samePagePath(useAuthStore.getState().peekRedirectUrl())
      const base = `${window.location.origin}/auth/callback`
      const withNext = next ? `${base}?next=${encodeURIComponent(next)}` : base
      const callbackUrl = withNext.length <= LOGIN_REDIRECT_MAX ? withNext : base
      const loginUrl =
        method === 'saml'
          ? await authService.getSamlLoginUrl(callbackUrl, options)
          : await authService.getLoginUrl(callbackUrl, options)
      window.location.replace(loginUrl)
    } catch {
      setError('Failed to initialize login')
      setLoading(false)
    }
  }

  const handleLocalLogin = async (e) => {
    e.preventDefault()
    setError(null)
    setLoading(true)

    try {
      const { token } = await authService.loginLocal(email, password)
      setToken(token)

      const redirectUrl = getAndClearRedirectUrl()
      if (redirectUrl) {
        window.location.href = redirectUrl
        return
      }

      navigate(POST_LOGIN_PATH)
    } catch (err) {
      setError(err.response?.data?.message || 'Invalid email or password')
    } finally {
      setLoading(false)
    }
  }

  const handleSignup = async () => {
    if (authMethod === 'local') {
      navigate('/register')
      return
    }

    setSignupLoading(true)
    try {
      const callbackUrl = `${window.location.origin}/signup/callback`
      const signupUrl = await authService.getSignupUrl(callbackUrl)
      window.location.replace(signupUrl)
    } catch {
      setError('Failed to initialize signup')
      setSignupLoading(false)
    }
  }

  if (!loadingAuthMethod && multiTenantPage) {
    return (
      <MultiTenantLogin
        error={error}
        loginLoading={loading}
        signupLoading={signupLoading}
        canSignup={SIGNUP_AUTH_METHODS.includes(authMethod)}
        onLogin={() => redirectToIdp(authMethod, error ? { promptLogin: true } : {})}
        onSignup={handleSignup}
      />
    )
  }

  if (loadingAuthMethod || (authMethod !== 'local' && !error)) {
    return <AuthPageLoader message="Redirecting to login..." />
  }

  if (authMethod !== 'local' && error) {
    return (
      <AuthCard>
        <Title order={2} ta="center" mb="lg">
          Welcome to Hoop
        </Title>
        <Alert color="red" mb="md">
          {error}
        </Alert>
        <Button fullWidth onClick={() => redirectToIdp(authMethod, { promptLogin: true })} loading={loading}>
          Try again
        </Button>
      </AuthCard>
    )
  }

  return (
    <AuthCard>
      <Title order={2} ta="center" mb="lg">
        Log in
      </Title>

      {error && (
        <Alert color="red" mb="md">
          {error}
        </Alert>
      )}

      <form onSubmit={handleLocalLogin}>
        <Stack>
          <TextInput
            label="Email"
            placeholder="Email"
            value={email}
            onChange={(e) => setEmail(e.target.value)}
            required
            type="email"
          />

          <PasswordInput
            label="Password"
            placeholder="Password"
            value={password}
            onChange={(e) => setPassword(e.target.value)}
            required
          />

          <Button type="submit" fullWidth loading={loading}>
            Log in
          </Button>
        </Stack>
      </form>

      <Text c="dimmed" size="sm" ta="center" mt="md">
        Don&apos;t have an account?{' '}
        <Anchor size="sm" onClick={handleSignup}>
          Create one
        </Anchor>
      </Text>
    </AuthCard>
  )
}

export default Login
