import { test, expect } from '@playwright/test'

test.use({ video: 'off', launchOptions: { executablePath: process.env.PLAYWRIGHT_CHROMIUM_EXECUTABLE } })

test('a fresh browser can stop a run it discovered after reload and start the next run', async ({page}) => {
  let phase = 'ready'
  const commands: Array<{method: string, input: Record<string,string>}> = []
  await page.route('**/apiService.DuckAPI/*', route => route.fulfill({ json: {} }))
  await page.route('**/apiService.DuckAPI/GetRunNumber', route =>
    route.fulfill({ json: {runNumber: phase === 'ready' ? 52 : 53} }))
  await page.route('**/apiService.RunLifecycleV2/*', async route => {
    const method = route.request().url().split('/').pop()!
    if (method === 'GetRunControlState') {
      return route.fulfill({ json: phase === 'ready'
        ? {
            phase, revision: 'active', actions: ['stop'],
            current: {
              runNumber: 52, runInstanceId: 'instance-A',
              services: [{ name: 'gdc-1', state: 'RUNNING', requirements: ['TCP listener'], readyComponents: ['TCP listener'] }],
            },
          }
        : { phase, revision: 'next-idle', actions: ['start'],
            latestOperation: {runNumber: 52, runInstanceId: 'instance-A', outcome: 'stopped'} } })
    }
    commands.push({method,input:route.request().postDataJSON()})
    phase = 'idle'
    await route.fulfill({json:{outcome:'accepted'}})
  })
  await page.goto('/daq/')
  const status = page.getByTestId('status-container')
  await expect(status).toContainText('State: READY')
  await expect(status).toContainText('Run number: 52')
  const controls = page.getByRole('region', {name:'Run control'})
  await expect(controls).not.toContainText('gdc-1')
  await expect(controls).not.toContainText('Run 52')
  await page.reload()
  await page.locator('#lock-controls').check()
  await page.getByTestId('stop-run-button').click()
  await expect(status).toContainText('State: IDLE')
  await expect(status).toContainText('Run number: 53')
  await page.getByTestId('start-run-button').click()
  await expect.poll(() => commands.length).toBe(2)
  expect(commands[0]).toEqual({method:'StopRunInstance',input:{requestId:expect.any(String),expectedRunInstanceId:'instance-A'}})
  expect(commands[1]).toEqual({method:'PrepareRun',input:{requestId:expect.any(String),expectedIdleRevision:'next-idle'}})
  expect(commands[0].input.requestId).not.toBe(commands[1].input.requestId)
})

test('a failed operation appears once in Messages across state refreshes', async ({page}) => {
  const operation = {operationId:'prepare-A', runNumber:52, outcome:'failed', detail:'equipment ping failed', updatedAt:'2026-12-01T10:00:00Z'}
  await page.route('**/apiService.DuckAPI/*', route => route.fulfill({ json: {} }))
  await page.route('**/apiService.RunLifecycleV2/GetRunControlState', route =>
    route.fulfill({ json: {phase:'idle', revision:'next-idle', actions:['start'], latestOperation:operation} }))
  await page.goto('/daq/')
  const message = page.getByText('Run 52: equipment ping failed', {exact:false})
  await expect(message).toBeVisible()
  const refresh = page.waitForResponse('**/apiService.RunLifecycleV2/GetRunControlState')
  await page.evaluate(() => window.dispatchEvent(new Event('focus')))
  await refresh
  await expect(page.getByRole('heading', {name:'Messages', exact:true}).locator('..')).toContainText('Run 52: equipment ping failed')
  await expect(message).toHaveCount(1)
})

test('reload discovers another client’s restart and restores controls after completion', async ({page}) => {
  let phase = 'restarting'
  await page.route('**/apiService.DuckAPI/*', route => route.fulfill({ json: {} }))
  await page.route('**/apiService.RunLifecycleV2/GetRunControlState', route => route.fulfill({
    json: {
      phase, revision: 'server-revision', actions: phase === 'idle' ? ['start'] : [],
      latestOperation: { action: 'restart', requestId: 'other-client', restartTargets: [
        {role: 'gdc', name: 'gdc-1', host: 'worker-1', state: phase === 'idle' ? 'ready' : 'restarting'}
      ] }
    }
  }))
  await page.goto('/daq/')
  await expect(page.getByRole('list', {name: 'Service restart progress'})).toContainText('gdc-1')
  await page.reload()
  await page.locator('#lock-controls').check()
  for (const id of ['start-run-button', 'stop-run-button', 'restart-services-button']) {
    await expect(page.getByTestId(id)).toBeDisabled()
  }
  phase = 'idle'
  await expect(page.getByRole('list', {name: 'Service restart progress'})).toContainText('ready')
  await expect(page.getByTestId('start-run-button')).toBeEnabled()
})
