import { createServer } from 'node:http'
import type { AddressInfo } from 'node:net'
import { expect, test, type Page, type WebSocketRoute } from '@playwright/test'

test.use({ video: 'off', launchOptions: { executablePath: process.env.PLAYWRIGHT_CHROMIUM_EXECUTABLE } })

async function openPanel(page: Page, panel: string) {
  const duck = 'http://localhost:4173'
  const host = createServer((_req, res) => {
    res.setHeader('Content-Type', 'text/html')
    res.end(`<!doctype html><script>
      addEventListener('message', e => {
        if (e.origin === '${duck}' && e.source === document.querySelector('iframe').contentWindow &&
            e.data.type === 'duck.panel.ready') document.body.dataset.panel = e.data.panel
      })
    </script><iframe width="1080" height="800" title="DUCK" src="${duck}/daq/panels/${panel}"
      onload="this.contentWindow.postMessage({type:'duck.panel.identify'}, '${duck}')"></iframe>`)
  })
  await new Promise<void>(resolve => host.listen(0, 'localhost', resolve))
  try {
    await page.goto('http://localhost:' + (host.address() as AddressInfo).port)
  } finally {
    host.close()
  }
  await expect(page.locator('body')).toHaveAttribute('data-panel', panel)
  return page.frameLocator('iframe')
}

test('monitoring shows live worker metrics and DUCK logs without run commands', async ({page}) => {
  await page.route('**/apiService.DuckAPI/*', route => {
    const method = route.request().url().split('/').pop()
    const json = method === 'GetToken' ? { token: 'test-token' }
      : method === 'GetGDCs' ? { gdcs: [{ name: 'gdc-1', enabled: true }] } : {}
    return route.fulfill({ json })
  })
  let subscribed: WebSocketRoute | undefined
  await page.routeWebSocket('**/connection/websocket', socket => {
    socket.onMessage(raw => {
      for (const line of String(raw).split('\n')) {
        const cmd = JSON.parse(line)
        if (cmd.connect) socket.send(JSON.stringify({ id: cmd.id, connect: { client: 'browser' } }))
        if (cmd.subscribe) {
          socket.send(JSON.stringify({ id: cmd.id, subscribe: {} }))
          subscribed = socket
        }
      }
    })
  })

  const frame = await openPanel(page, 'monitoring')
  await expect(frame.getByRole('heading', { name: 'Messages' })).toBeVisible()
  await expect(frame.getByText('GDC gdc-1', {exact: true}).first()).toBeAttached()
  await expect(frame.getByTestId('start-run-button')).toHaveCount(0)
  await expect(frame.getByTestId('stop-run-button')).toHaveCount(0)
  await expect.poll(() => !!subscribed).toBe(true)
  function publish(type: string, value: string) {
    subscribed!.send(JSON.stringify({push: {channel: 'duck', pub: {data: {
      host: 'gdc-1', timestamp: new Date().toISOString(), type, value,
    }}}}))
  }
  publish('metric', JSON.stringify({ EventCounter: 54321, ByteCounter: 8192, CurrentDataRate: 16,
    CurrentTrgRate: 30, AvgDataRate: 32, AvgTrgRate: 24 }))
  publish('info', 'Worker received test events')
  publish('debug', 'Worker debug detail')
  await expect(frame.getByRole('cell', {name: '54321', exact: true}).first()).toBeVisible()
  await expect(frame.getByText(/Worker received test events/)).toBeVisible()
  await frame.getByLabel('Show messages').check()
  await expect(frame.getByText(/Worker debug detail/)).toBeVisible()
})

test('configuration reads and saves through the DUCK API', async ({page}) => {
  await page.route('**/apiService.DuckAPI/*', route => route.fulfill({json:
    route.request().url().endsWith('/GetTopiConfiguration')
      ? {configuration: {daemonUrl: 'http://test-topi:8080', rabbitmqPort: 5672}} : {},
  }))
  const frame = await openPanel(page, 'configuration')
  for (const name of ['GDCs', 'LDCs', 'Equipments', 'Decoder', 'TOPI']) {
    await expect(frame.getByRole('tab', {name, exact: true})).toBeVisible()
  }
  await frame.getByRole('tab', {name: 'TOPI'}).click()
  const url = frame.getByLabel('TOPI daemon URL')
  await expect(url).toHaveValue('http://test-topi:8080')
  await url.fill('http://test-topi:8081')
  const saved = page.waitForRequest('**/apiService.DuckAPI/UpdateTopiConfiguration')
  await frame.getByRole('button', {name: 'Save TOPI settings'}).click()
  expect((await saved).postDataJSON().configuration.daemonUrl).toBe('http://test-topi:8081')
  await expect(frame.getByText('TOPI configuration saved')).toBeVisible()
})
