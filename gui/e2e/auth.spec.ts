import { test, expect, type Page } from '@playwright/test'

const roles = {
  reader: ['read'],
  operator: ['read', 'run_control'],
  manager: ['read', 'configuration'],
  admin: ['read', 'user_admin'],
}

for (const [name, permissions] of Object.entries(roles)) {
  test(`authenticates, gates routes and signs out as ${name}`, async ({page, context}) => {
    let refreshes = 0
    const user = {username: name, roles: permissions}
    const session = () => ({accessToken: 'access-' + refreshes, refreshToken: 'refresh-' + refreshes, expiresIn: 900, user})
    await context.route('**/apiService.Auth/*', route => {
      const body = route.request().postDataJSON()
      switch (route.request().url().split('/').pop()) {
        case 'GetAuthStatus': return route.fulfill({json: {enabled: true}})
        case 'Login':
          expect(body.username).toBe(name)
          return route.fulfill({json: session()})
        case 'Refresh':
          expect(body.refreshToken).toBe(session().refreshToken)
          refreshes++
          return route.fulfill({json: session()})
        case 'GetIdentity': return route.fulfill({json: user})
        case 'Logout':
          expect(body.refreshToken).toBe(session().refreshToken)
          return route.fulfill({json: {}})
        default: throw new Error('Unexpected auth request ' + route.request().url())
      }
    })
    await context.route('**/apiService.DuckAPI/*', route => {
      expect(route.request().headers().authorization).toBe('Bearer ' + session().accessToken)
      return route.fulfill({json: {}})
    })
    await context.route('**/apiService.RunLifecycleV2/*', route =>
      route.fulfill({json: {phase: 'idle', revision: 'server', actions: ['start', 'restart']}}))
    await context.routeWebSocket('**/connection/websocket', () => {})
    await page.goto('/daq/')
    await signIn(page, name)
    await expect(page.getByRole('link',{name:'Data taking'})).toBeVisible()
    await expect(page.getByTestId('start-run-button')).toHaveCount(permissions.includes('run_control') ? 1 : 0)
    const restart = page.getByTestId('restart-services-button')
    await expect(restart).toHaveCount(permissions.includes('run_control') ? 1 : 0)
    if (permissions.includes('run_control')) {
      await page.locator('#lock-controls').check()
      await restart.click()
      const dialog = page.getByRole('dialog', {name:'Restart acquisition services?'})
      await expect(dialog).toBeVisible()
      await dialog.getByRole('button', {name:'Cancel'}).click()
    }
    await expect(page.getByRole('link',{name:'Configuration',exact:true})).toHaveCount(permissions.includes('configuration') ? 1 : 0)
    await expect(page.getByRole('link',{name:'Users',exact:true})).toHaveCount(permissions.includes('user_admin') ? 1 : 0)
    if (name==='reader') {
      await page.goto('/daq/users')
      await expect(page.getByText('This page requires another role.',{exact:false})).toBeVisible()
      await page.getByRole('link',{name:'Go to data taking'}).click()
      expect(refreshes).toBeGreaterThan(0)
    }
    const revoked = page.waitForResponse('**/apiService.Auth/Logout')
    await page.getByRole('button', {name: 'Sign out (' + name + ')'}).click()
    expect((await revoked).ok()).toBe(true)
    await expect(page.getByRole('heading',{name:'Sign in to DUCK'})).toBeVisible()
  })
}

async function signIn(page: Page, name: string) {
  await page.getByLabel('Username', {exact: true}).fill(name)
  await page.getByLabel('Password', {exact: true}).fill('test-password')
  await page.getByRole('button', {name: 'Sign in', exact: true}).click()
  await expect(page).toHaveURL('/daq/')
  await expect(page.getByRole('button', {name: 'Sign out (' + name + ')'})).toBeVisible()
}

test('a copied tab signs in independently and both tabs survive reload', async ({page, context}) => {
  const versions = new Map<string, number>()
  const session = (name: string) => ({
    user: {username: name, roles: ['read']}, expiresIn: 900,
    accessToken: name + '-access', refreshToken: name + '-' + versions.get(name),
  })
  await context.route('**/apiService.Auth/*', route => {
    const method = route.request().url().split('/').pop()
    const body = route.request().postDataJSON()
    if (method === 'GetAuthStatus') return route.fulfill({json: {enabled: true}})
    if (method === 'Login') {
      versions.set(body.username, 1)
      return route.fulfill({json: session(body.username)})
    }
    if (method === 'Refresh') {
      const [name, version] = body.refreshToken.split('-')
      expect(Number(version)).toBe(versions.get(name))
      versions.set(name, Number(version) + 1)
      return route.fulfill({json: session(name)})
    }
    if (method === 'GetIdentity') {
      const name = route.request().headers().authorization.split(' ')[1].split('-')[0]
      return route.fulfill({json: session(name).user})
    }
    return route.fulfill({json: {}})
  })

  await page.goto('/daq/users')
  await signIn(page, 'first')
  const opened = context.waitForEvent('page')
  await page.evaluate(() => { window.open(location.href) })
  const copy = await opened
  await expect(copy.getByRole('heading', {name: 'Sign in to DUCK'})).toBeVisible()
  expect(versions.get('first')).toBe(1)
  await signIn(copy, 'second')
  await Promise.all([page.reload(), copy.reload()])
  await expect(page.getByRole('button', {name: 'Sign out (first)'})).toBeVisible()
  await expect(copy.getByRole('button', {name: 'Sign out (second)'})).toBeVisible()
  expect([...versions.values()]).toEqual([2, 2])
})

test('sign-out clears the tab during refresh and reports an unreachable logout service', async ({page}) => {
  const user = {username: 'reader', roles: ['read']}
  const session = {user, accessToken: 'access', refreshToken: 'first-refresh', expiresIn: 20}
  let releaseRefresh!: () => void
  const paused = new Promise<void>(resolve => { releaseRefresh = resolve })
  await page.route('**/apiService.Auth/*', async route => {
    const method = route.request().url().split('/').pop()
    if (method === 'GetAuthStatus') return route.fulfill({json: {enabled: true}})
    if (method === 'Login') return route.fulfill({json: session})
    if (method === 'Refresh') {
      await paused
      return route.fulfill({json: {...session, refreshToken: 'rotated-refresh'}})
    }
    if (method === 'Logout') {
      expect(route.request().postDataJSON().refreshToken).toBe('rotated-refresh')
      return route.fulfill({status: 503, json: {code: 'unavailable', message: 'offline'}})
    }
    return route.fulfill({json: user})
  })
  await page.goto('/daq/users')
  const refresh = page.waitForRequest('**/apiService.Auth/Refresh')
  await signIn(page, 'reader')
  await page.evaluate(() => window.dispatchEvent(new Event('focus')))
  await refresh
  await page.getByRole('button', {name: 'Sign out (reader)'}).click()
  await expect(page.getByRole('link', {name: 'Data taking'})).toHaveCount(0)
  expect(await page.evaluate(() => Object.values(sessionStorage))).not.toContain('first-refresh')
  const logout = page.waitForRequest('**/apiService.Auth/Logout')
  releaseRefresh()
  await logout
  await expect(page.getByRole('heading', {name: 'Sign in to DUCK'})).toBeVisible()
  await expect(page.getByRole('alert')).toContainText('Server revocation could not be confirmed')
  await page.reload()
  await expect(page.getByRole('heading', {name: 'Sign in to DUCK'})).toBeVisible()
})

test('a stale account form reloads the committed permissions before another save', async ({page}) => {
  const admin = {username: 'admin', roles: ['read', 'user_admin']}
  let revision = 'first'
  await page.route('**/apiService.Auth/*', route => {
    const method = route.request().url().split('/').pop()
    if (method === 'GetAuthStatus') return route.fulfill({json: {enabled: true}})
    if (method === 'Login') return route.fulfill({json: {user: admin, accessToken: 'a', refreshToken: 'r', expiresIn: 900}})
    if (method === 'GetIdentity') return route.fulfill({json: admin})
    const account = {username: 'operator', roles: revision === 'first' ? ['read','run_control'] : ['read'], revision}
    if (method === 'ListUsers') return route.fulfill({json: {users: [account]}})
    if (method === 'SaveUser') {
      const {user, password} = route.request().postDataJSON()
      if (user.revision !== revision) return route.fulfill({status: 409, json: {code: 'aborted', message: 'Account changed'}})
      expect(user.roles).toEqual(['read'])
      expect(password).toBeUndefined()
      return route.fulfill({json: {...account, revision: 'third'}})
    }
    return route.fulfill({json: {}})
  })
  await page.goto('/daq/users')
  await signIn(page, 'admin')
  await page.getByRole('link', {name: 'Users', exact: true}).click()
  await page.getByLabel('Account', {exact: true}).selectOption('operator')
  const role = page.getByLabel('Start and stop runs')
  await expect(role).toBeChecked()
  const password = page.getByLabel('New password', {exact: false})
  await password.fill('replacement-password')
  revision = 'second'
  await page.getByRole('button', {name: 'Save user'}).click()
  await expect(page.getByRole('alert')).toContainText('Review the refreshed settings')
  await expect(role).not.toBeChecked()
  await expect(password).toHaveValue('')
  await page.getByRole('button', {name: 'Save user'}).click()
  await expect(page.getByRole('status')).toContainText('User saved.')
})

test('a browser without Web Locks can sign in and keeps the session in memory', async ({page}) => {
  await page.addInitScript(() => Object.defineProperty(navigator, 'locks', {value: undefined}))
  const user = {username: 'reader', roles: ['read']}
  await page.route('**/apiService.Auth/*', route => {
    const method = route.request().url().split('/').pop()
    if (method === 'GetAuthStatus') return route.fulfill({json: {enabled: true}})
    if (method === 'Login') return route.fulfill({json: {user, accessToken: 'a', refreshToken: 'memory-only', expiresIn: 900}})
    return route.fulfill({json: user})
  })
  await page.goto('/daq/users')
  await signIn(page, 'reader')
  expect(await page.evaluate(() => Object.values(sessionStorage))).not.toContain('memory-only')
  await page.reload()
  await expect(page.getByRole('heading', {name: 'Sign in to DUCK'})).toBeVisible()
})
