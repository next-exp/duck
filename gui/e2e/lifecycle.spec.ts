import { test, expect } from '@playwright/test'

test.use({ video: 'off', launchOptions: { executablePath: process.env.PLAYWRIGHT_CHROMIUM_EXECUTABLE } })

test.beforeEach(async ({page}) => {
  await page.route('**/apiService.Auth/GetAuthStatus', route => route.fulfill({ json: {enabled:false} }))
})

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
      phase, revision: 'server-revision', actions: phase === 'idle' ? ['start','restart'] : [],
      latestOperation: { action: 'restart', requestId: 'other-client', acceptedAt:'2026-12-01T10:00:00Z', updatedAt:'2026-12-01T10:00:03Z',
        outcome:phase==='idle'?'succeeded':'accepted',
        restartEvents:[{service:'gdc-1 on worker-1',state:'restarting',at:'2026-12-01T10:00:01Z'}],
        restartTargets: [
        {role: 'gdc', name: 'gdc-1', host: 'worker-1', state: phase === 'idle' ? 'ready' : 'restarting'}
      ] }
    }
  }))
  await page.goto('/daq/')
  const log = page.getByRole('log', {name:'Messages'})
  await expect(log).toContainText('gdc-1 on worker-1: Service restart · restarting')
  await page.reload()
  await page.locator('#lock-controls').check()
  for (const id of ['start-run-button', 'stop-run-button', 'restart-services-button']) {
    await expect(page.getByTestId(id)).toBeDisabled()
  }
  phase = 'idle'
  await expect(log).toContainText('Service restart · ready')
  await expect(log.getByText('Service restart · restarting', {exact:false})).toHaveCount(1)
  await expect(log.locator('p').first()).toContainText('Service restart · succeeded')
  await expect(page.getByTestId('start-run-button')).toBeEnabled()
})

test('cancel leaves the failed run alone and confirmation targets that run', async ({page}) => {
  const commands: unknown[] = []
  await page.route('**/apiService.DuckAPI/*', route => route.fulfill({ json: {} }))
  await page.route('**/apiService.DuckAPI/RestartServices', route => {
    commands.push(route.request().postDataJSON())
    return route.fulfill({json:{success:true, operationId:'restart-1'}})
  })
  await page.route('**/apiService.RunLifecycleV2/GetRunControlState', route => route.fulfill({
    json: {phase:'failing', revision:'failed-revision', actions:['restart'], current:{runInstanceId:'failed-run', runNumber:52}},
  }))
  await page.goto('/daq/')
  await page.locator('#lock-controls').check()
  const restart = page.getByRole('button', {name:'Restart services', exact:true})
  const modal = page.getByRole('dialog', {name:'Restart acquisition services?'})
  await restart.click()
  await expect(modal).toContainText('run 52')
  await modal.getByRole('button', {name:'Cancel'}).click()
  await expect(modal).toBeHidden()
  expect(commands).toHaveLength(0)
  await restart.click()
  await modal.getByRole('button', {name:'Confirm restart'}).click()
  await expect(modal).toBeHidden()
  await expect.poll(() => commands).toEqual([{
    requestId:expect.any(String), expectedIdleRevision:'failed-revision', expectedRunInstanceId:'failed-run', recoverUnresponsive:true,
  }])
})
