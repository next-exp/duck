import { reactive, shallowRef } from 'vue'
import { Code, ConnectError, createClient, type Interceptor } from '@connectrpc/connect'
import { createConnectTransport } from '@connectrpc/connect-web'
import { tabSession } from './tabSession'
import { Auth } from '@/gen/auth_connect'
import type { Account, BrowserSession } from '@/gen/auth_pb'

export const baseUrl = import.meta.env.VITE_API_SERVER || 'http://localhost:1323/daq'
const publicAuth = createClient(Auth, createConnectTransport({ baseUrl }))
const storageKey = 'duck.refresh.' + new URL(baseUrl, window.location.href).href
const tab = tabSession(storageKey)
const warningKey = storageKey + '.logoutUnconfirmed'
export const logoutUnconfirmed = shallowRef(sessionStorage.getItem(warningKey) !== null)
export const authMode = reactive({ ready: false, enabled: true, signingOut: false, error: '' })
export const currentUser = shallowRef<Account>()
let access = ''
let expiresAt = 0
let refreshToken = ''
let refreshing: Promise<BrowserSession> | undefined

export function can(role: string) {
  if (!authMode.ready) return false
  if (!authMode.enabled) return role !== 'user_admin'
  return currentUser.value?.roles.includes(role) === true
}
function remember(session: BrowserSession) {
  refreshToken = session.refreshToken
  tab.store(refreshToken)
  currentUser.value = session.user
  access = session.accessToken
  expiresAt = Date.now() + session.expiresIn * 1000
}
function clearSession() {
  tab.clear()
  refreshToken = ''
  currentUser.value = undefined
  access = ''
  expiresAt = 0
}
function refresh() {
  if (authMode.signingOut) return Promise.reject(new ConnectError('Signing out', Code.Canceled))
  if (!refreshing) {
    if (!refreshToken) return Promise.reject(new ConnectError('Sign in to DUCK', Code.Unauthenticated))
    refreshing = publicAuth.refresh({ refreshToken }, {timeoutMs:8000}).then(session => {
      if (!authMode.signingOut) remember(session)
      return session
    }).catch(error => {
      if (!authMode.signingOut && ConnectError.from(error).code === Code.Unauthenticated) {
        const hadUser = !!currentUser.value
        clearSession()
        if (hadUser) window.location.reload()
      }
      throw error
    }).finally(() => { refreshing = undefined })
  }
  return refreshing
}
export async function initializeAuth() {
  authMode.error = ''
  try {
    authMode.enabled = (await publicAuth.getAuthStatus({}, {timeoutMs: 8000})).enabled
    if (authMode.enabled) refreshToken = await tab.restore()
    if (authMode.enabled && refreshToken) {
      try { await refresh() } catch (e) {
        if (ConnectError.from(e).code !== Code.Unauthenticated) throw e
      }
    } else if (!authMode.enabled) clearSession()
    authMode.ready = true
  } catch (error) {
    authMode.ready = false
    authMode.error = ConnectError.from(error).rawMessage
  }
}
export async function login(username: string, password: string) {
  const session = await publicAuth.login({ username, password }, {timeoutMs:15000})
  await tab.claim(session.refreshToken)
  remember(session)
  sessionStorage.removeItem(warningKey)
  logoutUnconfirmed.value = false
}
export async function logout() {
  if (authMode.signingOut) return
  authMode.signingOut = true
  let token = refreshToken
  const pending = refreshing
  clearSession()
  // Keep only a notice if the page closes before revocation is acknowledged.
  sessionStorage.setItem(warningKey, '1')
  let rotationConfirmed = true
  try {
    if (pending) {
      try {
        token = (await pending).refreshToken
      } catch (error) {
        rotationConfirmed = ConnectError.from(error).code === Code.Unauthenticated
      }
    }
    await publicAuth.logout({refreshToken: token}, {timeoutMs: 8000})
    if (rotationConfirmed) sessionStorage.removeItem(warningKey)
  } catch {
    // The next page shows the outstanding revocation notice.
  } finally {
    // Dispose subscriptions, stores and any open drafts before another login.
    window.location.reload()
  }
}
export const authorize: Interceptor = next => async req => {
  if (!authMode.enabled) return next(req)
  if (!access || Date.now() + 30000 >= expiresAt) await refresh()
  if (authMode.signingOut) throw new ConnectError('Signing out', Code.Canceled)
  const sent = access
  req.header.set('Authorization', 'Bearer ' + sent)
  try { return await next(req) } catch (error) {
    const code = ConnectError.from(error).code
    if (code === Code.PermissionDenied) {
      // Reflect role edits in the open page as well as enforcing them in the API.
      await checkIdentity()
      throw error
    }
    if (code !== Code.Unauthenticated) throw error
    if (access === sent) await refresh()
    if (authMode.signingOut) throw new ConnectError('Signing out', Code.Canceled)
    req.header.set('Authorization', 'Bearer ' + access)
    return next(req)
  }
}
export async function checkIdentity() {
  if (authMode.signingOut || !authMode.enabled || !currentUser.value) return
  if (Date.now() + 30000 >= expiresAt) await refresh()
  if (authMode.signingOut) return
  try {
    const user = await publicAuth.getIdentity({}, {headers:{Authorization:'Bearer ' + access}})
    if (!authMode.signingOut) currentUser.value = user
  } catch (error) {
    if (ConnectError.from(error).code !== Code.Unauthenticated) throw error
    await refresh()
  }
}
export const authClient = createClient(Auth, createConnectTransport({baseUrl, interceptors:[authorize]}))
