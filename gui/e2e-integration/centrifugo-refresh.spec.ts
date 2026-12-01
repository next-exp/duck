import { expect, test, type Browser, type Page } from '@playwright/test'

// Run against an authenticated fixture with a read-only account and a real broker.
const url = process.env.DUCK_AUTH_E2E_URL
const username = process.env.DUCK_AUTH_E2E_USERNAME
const password = process.env.DUCK_AUTH_E2E_PASSWORD

// Connect frames contain signed credentials. Keep them out of test artifacts.
test.use({ trace: 'off', video: 'off', screenshot: 'off' })

function observeBroker(page: Page) {
  const state = { connections: 0, subscriptions: 0, closures: 0, ttl: 0, firstExpiry: 0, latestExpiry: 0, inPlaceRefreshes: 0 }
  page.on('websocket', socket => {
    if (!socket.url().includes('/connection/websocket')) return
    const pending = new Map<number, { method: string, expiry: number }>()
    socket.on('framesent', frame => {
      for (const line of frame.payload.toString().split('\n').filter(Boolean)) {
        const cmd = JSON.parse(line)
        const method = ['connect', 'refresh', 'subscribe'].find(name => cmd[name])
        if (!method) continue
        const jwt = cmd[method].token
        const expiry = jwt ? JSON.parse(Buffer.from(jwt.split('.')[1], 'base64url').toString()).exp : 0
        pending.set(cmd.id, { method, expiry })
      }
    })
    socket.on('framereceived', frame => {
      for (const line of frame.payload.toString().split('\n').filter(Boolean)) {
        const reply = JSON.parse(line)
        const request = pending.get(reply.id)
        if (!request) continue
        pending.delete(reply.id)
        if (!reply[request.method]) continue
        if (request.method === 'subscribe') {
          state.subscriptions++
          continue
        }
        state.latestExpiry = request.expiry
        if (request.method === 'refresh') {
          state.inPlaceRefreshes++
          continue
        }
        state.connections++
        if (state.connections === 1) {
          state.firstExpiry = request.expiry
          state.ttl = reply.connect.ttl
        }
      }
    })
    socket.on('close', () => { state.closures++ })
  })
  return state
}

async function openMonitor(browser: Browser, interrupt: (issuance: number) => boolean) {
  const page = await browser.newPage()
  const state = observeBroker(page)
  let calls = 0
  await page.route('**/apiService.DuckAPI/GetToken', route => {
    if (!interrupt(++calls)) return route.continue()
    return route.fulfill({ status: 503, json: { code: 'unavailable', message: 'Test issuer temporarily unavailable' } })
  })
  await page.goto(url!)
  await page.getByLabel('Username', { exact: true }).fill(username!)
  await page.getByLabel('Password', { exact: true }).fill(password!)
  await page.getByRole('button', { name: 'Sign in', exact: true }).click()
  await expect.poll(() => state.subscriptions).toBe(1)
  expect(state.ttl).toBeGreaterThanOrEqual(295)
  expect(state.ttl).toBeLessThanOrEqual(300)
  return { page, state }
}

test('renews a real five-minute connection token and obtains a fresh one after disconnection', async ({ browser }) => {
  test.skip(!url || !username || !password, 'requires an authenticated DUCK test deployment')
  test.setTimeout(420_000)
  let issuerUnavailable = true
  const [retry, outage] = await Promise.all([
    openMonitor(browser, issuance => issuance === 2),
    openMonitor(browser, issuance => issuance > 1 && issuerUnavailable),
  ])
  try {
    await Promise.all([
      expect.poll(() => retry.state.inPlaceRefreshes, { timeout: 330_000 }).toBe(1),
      expect.poll(() => outage.state.closures, { timeout: 365_000 }).toBeGreaterThan(0),
    ])
    expect(retry.state.closures).toBe(0)
    expect(retry.state.connections).toBe(1)
    expect(retry.state.latestExpiry).toBeGreaterThan(retry.state.firstExpiry)
    expect(outage.state.inPlaceRefreshes).toBe(0)
    expect(Date.now() / 1000).toBeGreaterThanOrEqual(outage.state.firstExpiry)

    issuerUnavailable = false
    await expect.poll(() => outage.state.subscriptions, { timeout: 45_000 }).toBe(2)
    expect(outage.state.connections).toBe(2)
    expect(outage.state.latestExpiry).toBeGreaterThan(outage.state.firstExpiry)
  } finally {
    await Promise.all([retry.page.close(), outage.page.close()])
  }
})
