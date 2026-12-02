import { test, expect } from '@playwright/test'

test('discovers authentication, rotates the session on reload and gates direct routes', async ({page}) => {
  let login = '', refreshes = 0
  const roles: Record<string,string[]> = {reader:['read'], operator:['read','run_control'], manager:['read','configuration'], admin:['read','user_admin']}
  const session = () => ({accessToken:'access-' + refreshes,refreshToken:'refresh-' + refreshes,expiresIn:900,user:{username:login,roles:roles[login]}})
  await page.route('**/apiService.Auth/*', async route => {
    const method = route.request().url().split('/').pop()
    const body = route.request().postDataJSON()
    if (method === 'GetAuthStatus') return route.fulfill({json:{enabled:true}})
    if (method === 'Login') {login=body.username;return route.fulfill({json:session()})}
    if (method === 'Refresh') {expect(body.refreshToken).toBe('refresh-' + refreshes);refreshes++;return route.fulfill({json:session()})}
    if (method === 'GetIdentity') return route.fulfill({json:session().user})
    return route.fulfill({json:{}})
  })
  await page.route('**/apiService.DuckAPI/*', route => {
    expect(route.request().headers().authorization).toBe('Bearer access-' + refreshes)
    return route.fulfill({json:{}})
  })
  await page.route('**/apiService.RunLifecycleV2/*', route => route.fulfill({json:{phase:'idle',revision:'server',actions:['start','restart']}}))
  await page.goto('/daq/')
  for (const [name, permissions] of Object.entries(roles)) {
    await page.getByLabel('Username',{exact:true}).fill(name)
    await page.getByLabel('Password',{exact:true}).fill('test-password')
    await page.getByRole('button',{name:'Sign in',exact:true}).click()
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
    await page.getByRole('button',{name:'Sign out ('+name+')'}).click()
    await expect(page.getByRole('heading',{name:'Sign in to DUCK'})).toBeVisible()
  }
})
