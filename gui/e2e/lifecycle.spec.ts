import { test, expect } from '@playwright/test'

test.use({ video: 'off', launchOptions: { executablePath: process.env.PLAYWRIGHT_CHROMIUM_EXECUTABLE } })

test('a fresh browser can stop a run it discovered after reload and start the next run', async ({page}) => {
  let phase = 'ready'
  const commands: Array<{method: string, input: Record<string,string>}> = []
  await page.route('**/apiService.DuckAPI/*', route => route.fulfill({ json: {} }))
  await page.route('**/apiService.RunLifecycleV2/*', async route => {
    const method = route.request().url().split('/').pop()!
    if (method === 'GetRunControlState') {
      return route.fulfill({ json: phase === 'ready'
        ? { phase, revision: 'active', actions: ['stop'], current: {runNumber: 52, runInstanceId: 'instance-A'} }
        : { phase, revision: 'next-idle', actions: ['start'] } })
    }
    commands.push({method,input:route.request().postDataJSON()})
    phase = 'idle'
    await route.fulfill({json:{outcome:'accepted'}})
  })
  await page.goto('/daq/')
  await expect(page.getByRole('status').filter({hasText:'Run 52'})).toBeVisible()
  await page.reload()
  await page.locator('#lock-controls').check()
  await page.getByTestId('stop-run-button').click()
  await page.getByTestId('start-run-button').click()
  await expect.poll(() => commands.length).toBe(2)
  expect(commands[0]).toEqual({method:'StopRunInstance',input:{requestId:expect.any(String),expectedRunInstanceId:'instance-A'}})
  expect(commands[1]).toEqual({method:'PrepareRun',input:{requestId:expect.any(String),expectedIdleRevision:'next-idle'}})
  expect(commands[0].input.requestId).not.toBe(commands[1].input.requestId)
})
