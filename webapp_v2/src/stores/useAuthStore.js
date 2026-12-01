import { create } from 'zustand'
import { useUserStore } from '@/stores/useUserStore'

// Helper to get cookie value by name
const getCookieValue = (cookieName) => {
  if (typeof document === 'undefined') return null

  const cookies = document.cookie.split('; ')
  const targetCookie = cookies.find((cookie) => cookie.startsWith(`${cookieName}=`))
  return targetCookie ? targetCookie.substring(cookieName.length + 1) : null
}

// Helper to clear a cookie
const clearCookie = (cookieName) => {
  if (typeof document === 'undefined') return
  document.cookie = `${cookieName}=; max-age=0; path=/`
}

const REDIRECT_KEY = 'redirect-after-auth'
const REDIRECT_AT_KEY = 'redirect-after-auth-at'
const REDIRECT_ENDED_KEY = 'redirect-after-auth-session-ended'

// The account a JWT names (`sub`), or null for an opaque token: some OIDC
// providers hand the browser one.
export function tokenSubject(token) {
  try {
    const payload = token.split('.')[1].replace(/-/g, '+').replace(/_/g, '/')
    return JSON.parse(atob(payload)).sub || null
  } catch {
    return null
  }
}

export const useAuthStore = create((set, get) => ({
  // The token of this tab's sign-in. Stores reset when it changes, as an
  // account change, so a renewal leaves it as it was. Never send it: getToken()
  // returns the current one.
  token: localStorage.getItem('jwt-token') || null,
  isAuthenticated: !!localStorage.getItem('jwt-token'),

  // The token to send. Read on every call, never kept in memory: the gateway
  // renews it (X-New-Access-Token) and the CLJS app stores its renewals here.
  getToken: () => localStorage.getItem('jwt-token'),

  // Stores the token the gateway renewed for a request sent with `sent`, only
  // while `sent` is still the current token: a response that lands after a
  // logout or another sign-in must not bring the old token back.
  renewToken: (sent, renewed) => {
    if (renewed && sent && localStorage.getItem('jwt-token') === sent) {
      localStorage.setItem('jwt-token', renewed)
    }
  },

  // Initialize token from cookies or query params (used on callback)
  initializeToken: () => {
    const searchParams = new URLSearchParams(window.location.search)
    const token = getCookieValue('hoop_access_token') || searchParams.get('token')

    if (token) {
      localStorage.setItem('jwt-token', token)
      clearCookie('hoop_access_token')
      set({ token, isAuthenticated: true })
      return token
    }

    return get().token
  },

  setToken: (token) => {
    localStorage.setItem('jwt-token', token)
    set({ token, isAuthenticated: true })
  },

  // Clearing the token is not enough. ProtectedRoute skips /userinfo when the user
  // store already holds someone, so a second sign-in in the same tab would run with the
  // previous account's identity, admin flag and license until a full reload.
  logout: () => {
    localStorage.removeItem('jwt-token')
    set({ token: null, isAuthenticated: false })
    useUserStore.getState().clear()
  },

  // Save current URL for redirect after auth. Per tab: sessionStorage survives
  // this tab's round trip to the IdP, and another tab's 401 cannot overwrite it
  // (an old tab with a stale token sent a new sign-in to its own page).
  // The time goes with it, and whether a session just ended (the person had
  // a token the gateway refused), so the login page can tell an ended session
  // from a login left halfway (see pages/Auth/Login/sessionEnded.js).
  saveRedirectUrl: (url, { sessionEnded = false } = {}) => {
    sessionStorage.setItem(REDIRECT_KEY, url)
    sessionStorage.setItem(REDIRECT_AT_KEY, String(Date.now()))
    if (sessionEnded) sessionStorage.setItem(REDIRECT_ENDED_KEY, '1')
    else sessionStorage.removeItem(REDIRECT_ENDED_KEY)
  },

  // The saved URL, left in place: the login carries it to the IdP and back.
  peekRedirectUrl: () => sessionStorage.getItem(REDIRECT_KEY) || localStorage.getItem(REDIRECT_KEY),

  // When this tab saved its URL (ms), or null. The legacy CLJS app saves no time.
  redirectSavedAt: () => {
    const at = Number(sessionStorage.getItem(REDIRECT_AT_KEY))
    return at > 0 ? at : null
  },

  // True when this tab saved its URL because a session ended.
  redirectAfterSessionEnded: () => sessionStorage.getItem(REDIRECT_ENDED_KEY) === '1',

  // Get and clear redirect URL. localStorage is where the legacy CLJS app saves
  // it, so it is read when this tab saved none.
  getAndClearRedirectUrl: () => {
    const url = sessionStorage.getItem(REDIRECT_KEY) || localStorage.getItem(REDIRECT_KEY)
    sessionStorage.removeItem(REDIRECT_KEY)
    sessionStorage.removeItem(REDIRECT_AT_KEY)
    sessionStorage.removeItem(REDIRECT_ENDED_KEY)
    localStorage.removeItem(REDIRECT_KEY)
    return url
  },
}))
