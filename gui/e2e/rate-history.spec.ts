import { test, expect, type Page } from '@playwright/test'

test.use({ timezoneId: 'Europe/Madrid', locale: 'es-ES' })

const hour = 3_600_000

async function openHistory(page: Page, {fleetSize = () => 1, origin = Date.parse('2026-11-04T12:00:00Z')} = {}) {
  const end = origin + hour
  const requests: Record<string, any>[] = []
  const errors: string[] = []
  page.on('pageerror', error => errors.push(error.message))
  await page.route('**/apiService.Auth/GetAuthStatus', route => route.fulfill({ json: {enabled:false} }))
  await page.route('**/apiService.RunLifecycleV2/GetRunControlState', route =>
    route.fulfill({json: {phase: 'idle', revision: 'server', actions: ['start', 'restart']}}))
  await page.route('**/apiService.DuckAPI/*', async route => {
    const method = route.request().url().split('/').pop()
    let body: any = {}
    if (method === 'GetRunNumber') body = { runNumber: 123 }
    else if (method === 'GetGDCs') body = { gdcs: Array.from({ length: fleetSize() }, (_, i) => ({ id: i + 1, name: `gdc${i + 1}next`, enabled: true })) }
    else if (method === 'GetLDCs') body = { ldcs: Array.from({ length: fleetSize() }, (_, i) => ({ id: i + 1, name: `ldc${i + 1}next`, enabled: true })) }
    else if (method === 'GetToken') body = { token: '' }
    else if (method === 'CheckDisabled') body = { warnings: {} }
    else if (method === 'GetRateHistory') {
      const request = route.request().postDataJSON()
      requests.push(request)
      if (request.run === 999) body = { run: 999, hasData: false, bins: [], gdcs: [] }
      else {
        const from = request.from ? Date.parse(request.from) : origin
        const to = request.to ? Date.parse(request.to) : end
        const width = Math.max(5, Math.ceil((to - from) / 1000 / Math.min(request.maxPoints ?? 1000, 300) / 5) * 5)
        const bins = []
        for (let start = from, i = 0; start < to; start += width * 1000, i++) {
          const complete = i !== 3
          bins.push({ start: new Date(start).toISOString(), end: new Date(Math.min(to, start + width * 1000)).toISOString(), ...(complete ? { triggerRateHz: i === 2 ? 0 : 120 + 20 * Math.sin(i / 10), byteRate: 50000 } : {}), complete, coverage: complete ? 1 : 0.5 })
        }
        body = { run: 123, hasData: true, from: new Date(from).toISOString(), to: new Date(to).toISOString(), latestSample: new Date(end).toISOString(), runStart: new Date(origin).toISOString(), binWidthSeconds: width, gdcs: ['gdc1next', 'gdc2next'], coverageBasis: 'observed_run_history', bins }
      }
    }
    await route.fulfill({ json: body, headers: { 'access-control-allow-origin': '*' } })
  })
  await page.goto('/daq/')
  const panel = page.getByTestId('rate-history-panel')
  await expect(panel.getByRole('heading', { name: 'Trigger rate history' })).toBeVisible()
  await expect(panel.locator('canvas')).toBeVisible()
  return {panel, requests, errors}
}

test('draws the time axis and tooltip in the browser time zone', async ({ page }) => {
  const labels = new Set<string>()
  await page.exposeFunction('recordChartLabel', (text: string) => { labels.add(text) })
  await page.addInitScript(() => {
    // ECharts paints the axis on canvas, so the tick labels have no DOM nodes.
    const fillText = CanvasRenderingContext2D.prototype.fillText
    CanvasRenderingContext2D.prototype.fillText = function (text, ...position) {
      if (this.canvas.closest('[data-testid="rate-history-canvas"]')) {
        (window as Window & { recordChartLabel: (text: string) => void }).recordChartLabel(text)
      }
      fillText.call(this, text, ...position)
    }
  })
  const {panel} = await openHistory(page)
  // The fixture runs from 12:00 to 13:00 UTC, or 13:00 to 14:00 in Madrid.
  await expect.poll(() => [...labels]).toEqual(expect.arrayContaining([
    'Europe/Madrid', expect.stringMatching(/^13:[1-5]\d$/),
  ]))
  await panel.getByTestId('rate-history-canvas').hover()
  await expect.poll(() => [...labels]).toContainEqual(expect.stringMatching(/04\/11\/2026.*13:\d\d:\d\d[.,]\d{3}/))
})

test('rate history loads detailed windows and restores Auto for the current run', async ({ page }) => {
  const {panel, requests, errors} = await openHistory(page)
  await expect(panel.getByText(/incomplete coverage/)).toBeVisible()
  await expect.poll(() => requests.length).toBeGreaterThan(0)
  await page.getByTestId('rate-history-chart').scrollIntoViewIfNeeded()
  await expect(panel.getByRole('button', { name: 'Back', exact: true })).toBeDisabled()
  await panel.getByRole('button', { name: 'Select range', exact: true }).click()
  await expect(panel.getByRole('button', { name: 'Cancel selection', exact: true })).toHaveAttribute('aria-pressed', 'true')
  const selectionBox = await page.getByTestId('rate-history-canvas').boundingBox()
  if (!selectionBox) throw new Error('Selection canvas not visible')
  await page.mouse.move(selectionBox.x + selectionBox.width * 0.25, selectionBox.y + 120)
  await page.mouse.down()
  await page.mouse.move(selectionBox.x + selectionBox.width * 0.65, selectionBox.y + 120, { steps: 12 })
  await page.mouse.up()
  await expect(panel.getByRole('button', { name: 'Manual', exact: true })).toHaveAttribute('aria-pressed', 'true')
  await expect.poll(() => requests.some(request => request.from && request.to)).toBe(true)
  await panel.getByRole('button', { name: 'Back', exact: true }).click()
  await expect(panel.getByRole('button', { name: 'Auto', exact: true })).toHaveAttribute('aria-pressed', 'true')
  await expect(panel.getByRole('button', { name: 'Back', exact: true })).toBeDisabled()
  await page.getByTestId('rate-history-canvas').scrollIntoViewIfNeeded()
  const beforeZoom = requests.length
  const box = await page.getByTestId('rate-history-chart').boundingBox()
  if (!box) throw new Error('Chart not visible')
  await page.mouse.move(box.x + box.width / 2, box.y + box.height / 2)
  await page.keyboard.down('Control')
  await page.mouse.wheel(0, -400)
  await page.keyboard.up('Control')
  await expect(panel.getByRole('button', { name: 'Manual', exact: true })).toHaveAttribute('aria-pressed', 'true')
  await expect.poll(() => requests.slice(beforeZoom).some(request => request.from && request.to && Date.parse(request.to) - Date.parse(request.from) < hour)).toBe(true)
  await expect(panel.getByLabel('From', {exact: true})).toHaveValue(/^2026-11-04T13:/)
  await panel.getByLabel('From', {exact: true}).fill('2026-11-04T13:15')
  await panel.getByLabel('To', {exact: true}).fill('2026-11-04T13:30')
  await panel.getByRole('button', { name: 'Apply window', exact: true }).click()
  await expect.poll(() => requests.some(request => request.from === '2026-11-04T12:15:00Z' && request.to === '2026-11-04T12:30:00Z')).toBe(true)
  await panel.getByRole('button', { name: 'Auto', exact: true }).click()
  await expect.poll(() => requests[requests.length - 1]?.from).toBeUndefined()
  await expect(panel.getByRole('button', { name: 'Auto', exact: true })).toHaveAttribute('aria-pressed', 'true')
  await expect(panel.getByText('Run 123', {exact: true})).toBeVisible()
  expect(errors).toEqual([])
})

test('preserves both occurrences of a repeated local time when applying a range', async ({page}) => {
  const first = '2026-10-25T00:15:12.123Z', second = '2026-10-25T01:15:12.123Z'
  const {panel, requests} = await openHistory(page, {origin: Date.parse(first)})
  await panel.getByRole('button', {name: 'Manual', exact: true}).click()
  await expect(panel.getByLabel('From', {exact: true})).toHaveValue('2026-10-25T02:15:12.123')
  await expect(panel.getByLabel('To', {exact: true})).toHaveValue('2026-10-25T02:15:12.123')
  await expect(panel.getByLabel('From occurrence')).toHaveValue(String(Date.parse(first)))
  await expect(panel.getByLabel('To occurrence')).toHaveValue(String(Date.parse(second)))
  await panel.getByRole('button', {name: 'Apply window'}).click()
  await expect.poll(() => requests.some(r => r.from === first && r.to === second)).toBe(true)
  await panel.getByLabel('From', {exact: true}).fill('2026-10-25T02:10')
  await panel.getByLabel('From occurrence').selectOption({label: 'Second occurrence'})
  await panel.getByRole('button', {name: 'Apply window'}).click()
  await expect.poll(() => requests.some(r => r.from === '2026-10-25T01:10:00Z' && r.to === second)).toBe(true)
})

test('rejects a skipped local time and accepts the first hour after the clock change', async ({page}) => {
  const {panel, requests} = await openHistory(page, {origin: Date.parse('2026-03-29T00:45:00Z')})
  await panel.getByRole('button', {name: 'Manual', exact: true}).click()
  const from = panel.getByLabel('From', {exact: true})
  await expect(from).toHaveValue(/^2026-03-29T01:45/)
  await expect(panel.getByLabel('To', {exact: true})).toHaveValue(/^2026-03-29T03:45/)
  await from.fill('2026-03-29T02:30')
  await expect(panel.getByRole('alert')).toContainText('This time does not exist')
  await expect(panel.getByRole('button', {name: 'Apply window'})).toBeDisabled()
  await from.fill('2026-03-29T03:15')
  await panel.getByRole('button', {name: 'Apply window'}).click()
  await expect.poll(() => requests.some(r => r.from === '2026-03-29T01:15:00Z' && r.to === '2026-03-29T01:45:00Z')).toBe(true)
})

test('rate history fits mobile and desktop layouts as the worker fleet changes', async ({ page }) => {
  let fleetSize = 1
  const {panel, errors} = await openHistory(page, {fleetSize: () => fleetSize})
  const statisticsBox = await page.getByTestId('run-statistics-container').boundingBox()
  const historyBox = await panel.boundingBox()
  expect(statisticsBox!.x + statisticsBox!.width).toBeLessThan(historyBox!.x)
  expect(Math.abs(statisticsBox!.y - historyBox!.y)).toBeLessThan(16)
  await page.setViewportSize({ width: 390, height: 844 })
  await expect(panel.locator('canvas')).toBeVisible()
  const mobileStatistics = await page.getByTestId('run-statistics-container').boundingBox()
  const mobileHistory = await panel.boundingBox()
  expect(mobileHistory!.y).toBeGreaterThanOrEqual(mobileStatistics!.y + mobileStatistics!.height)
  expect((await panel.boundingBox())!.width).toBeLessThanOrEqual(390)
  await page.screenshot({ path: '/tmp/duck-rate-history-mobile.png', fullPage: true })
  await page.setViewportSize({ width: 1440, height: 1000 })
  await expect(panel.getByRole('spinbutton')).toHaveCount(0)
  await expect(panel.getByRole('button', { name: 'Load', exact: true })).toHaveCount(0)
  await expect(panel.getByRole('button', { name: 'Live run', exact: true })).toHaveCount(0)
  await expect(panel.getByText('Run 123', { exact: true })).toBeVisible()
  await page.screenshot({ path: '/tmp/duck-rate-history-desktop.png', fullPage: true })
  fleetSize = 2
  await page.reload()
  await expect(panel.locator('canvas')).toBeVisible()
  await expect(page.getByRole('cell', {name: 'GDC gdc2next', exact: true})).toBeVisible()
  const hdStatistics = await page.getByTestId('run-statistics-container').boundingBox()
  const hdHistory = await panel.boundingBox()
  expect(hdStatistics!.x + hdStatistics!.width).toBeLessThan(hdHistory!.x)
  expect(hdHistory!.width).toBeGreaterThan(450)
  fleetSize = 7
  await page.reload()
  await expect(panel.locator('canvas')).toBeVisible()
  await expect(page.getByRole('cell', {name: 'GDC gdc7next', exact: true})).toBeVisible()
  const largeStatistics = await page.getByTestId('run-statistics-container').boundingBox()
  const largeHistory = await panel.boundingBox()
  expect(largeHistory!.y).toBeGreaterThanOrEqual(largeStatistics!.y + largeStatistics!.height)

  await page.setViewportSize({ width: 1920, height: 1080 })
  const table = page.getByTestId('statistics-table-desktop')
  const headers = table.locator('thead th')
  await expect(headers).toHaveCount(15)
  await expect(headers.last()).toHaveText('LDC ldc7next')
  await expect(headers.last()).toBeInViewport({ ratio: 1 })
  const label = table.getByRole('cell', { name: 'Current trigger rate', exact: true })
  const labelLines = await label.evaluate(cell => {
    const range = document.createRange()
    range.selectNodeContents(cell)
    return range.getClientRects().length
  })
  expect(labelLines).toBe(1)
  expect(errors).toEqual([])
})
