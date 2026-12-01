import { reactive, shallowRef } from 'vue'
import { Code, ConnectError, createClient, type Interceptor } from '@connectrpc/connect'
import { createConnectTransport } from '@connectrpc/connect-web'
import { Auth } from '@/gen/auth_connect'
import type { Account, BrowserSession } from '@/gen/auth_pb'

export const baseUrl = import.meta.env.VITE_API_SERVER || 'http://localhost:1323/daq'
const publicAuth = createClient(Auth, createConnectTransport({ baseUrl }))
const storageKey = 'duck.refresh.' + new URL(baseUrl, window.location.href).href
export const authMode = reactive({ ready: false, enabled: true, error: '' })
export const currentUser = shallowRef<Account>()
let access = ''
let expiresAt = 0
let signingOut = false
let refreshing: Promise<void> | undefined

export function can(role: string) {
  if (!authMode.ready) return false
  if (!authMode.enabled) return role !== 'user_admin'
  return currentUser.value?.roles.includes(role) === true
}
function remember(session: BrowserSession) {
  sessionStorage.setItem(storageKey, session.refreshToken)
  currentUser.value = session.user
  access = session.accessToken
  expiresAt = Date.now() + session.expiresIn * 1000
}
function forget() {
  const hadUser = !!currentUser.value
  sessionStorage.removeItem(storageKey)
  currentUser.value = undefined
  access = ''
  expiresAt = 0
  // Drop Pinia data, active subscriptions and any configuration drafts.
  if (hadUser) window.location.reload()
}
function refresh() {
  if (signingOut) return Promise.reject(new ConnectError('Signing out', Code.Canceled))
  if (!refreshing) {
    const refreshToken = sessionStorage.getItem(storageKey)
    if (!refreshToken) return Promise.reject(new ConnectError('Sign in to DUCK', Code.Unauthenticated))
    refreshing = publicAuth.refresh({ refreshToken }, {timeoutMs:8000}).then(remember).catch(error => {
      if (ConnectError.from(error).code === Code.Unauthenticated) forget()
      throw error
    }).finally(() => { refreshing = undefined })
  }
  return refreshing
}
export async function initializeAuth() {
  authMode.error = ''
  try {
    authMode.enabled = (await publicAuth.getAuthStatus({}, {timeoutMs: 8000})).enabled
    if (authMode.enabled && sessionStorage.getItem(storageKey)) {
      try { await refresh() } catch (e) {
        if (ConnectError.from(e).code !== Code.Unauthenticated) throw e
      }
    } else if (!authMode.enabled) sessionStorage.removeItem(storageKey)
    authMode.ready = true
  } catch (error) {
    authMode.ready = false
    authMode.error = ConnectError.from(error).rawMessage
  }
}
export async function login(username: string, password: string) {
  remember(await publicAuth.login({ username, password }, {timeoutMs:15000}))
}
export async function logout() {
  signingOut = true
  try {
    if (refreshing) await refreshing
    const token = sessionStorage.getItem(storageKey)
    if (token) await publicAuth.logout({refreshToken: token}, {timeoutMs: 8000})
    forget()
  } finally { signingOut = false }
}
export const authorize: Interceptor = next => async req => {
  if (!authMode.enabled) return next(req)
  if (signingOut) throw new ConnectError('Signing out', Code.Canceled)
  if (!access || Date.now() + 30000 >= expiresAt) await refresh()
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
    req.header.set('Authorization', 'Bearer ' + access)
    return next(req)
  }
}
export async function checkIdentity() {
  if (signingOut || !authMode.enabled || !currentUser.value) return
  if (Date.now() + 30000 >= expiresAt) await refresh()
  try {
    currentUser.value = await publicAuth.getIdentity({}, {headers:{Authorization:'Bearer ' + access}})
  } catch (error) {
    if (ConnectError.from(error).code !== Code.Unauthenticated) throw error
    await refresh()
  }
}
export const authClient = createClient(Auth, createConnectTransport({baseUrl, interceptors:[authorize]}))
