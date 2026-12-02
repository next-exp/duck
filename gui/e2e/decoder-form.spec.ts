import type { Page } from '@playwright/test'
import { test, expect } from './fixtures'

const update = '**/apiService.DuckAPI/UpdateDecoderConfiguration'

async function fillValidConfig(page: Page) {
  await page.getByLabel('External trigger').fill('1')
  await page.getByLabel('Trigger code 1').fill('100')
  await page.getByLabel('Trigger code 2').fill('200')
  await page.getByLabel('Database host').fill('localhost')
  await page.getByLabel('Database user').fill('test_user')
  await page.getByLabel('Database password').fill('test_pass')
  await page.getByLabel('Database name').fill('test_db')
}

test.describe('Decoder Configuration Form', () => {
  test.beforeEach(async ({ page, mockApi }) => {
    await page.goto('/daq/detector')
    await page.getByRole('tab', {name: 'Decoder'}).click()
    await expect(page.getByRole('heading', {name: 'Decoder configuration'})).toBeVisible()
  })

  test('should display decoder configuration form', async ({ page }) => {
    await expect(page.getByTestId('decoder-submit-button')).toBeVisible()
    await expect(page.getByLabel('External trigger')).toHaveValue('0')
  })

  test('should validate empty required fields', async ({ page }) => {
    await page.getByLabel('Database host').fill('')
    await page.getByTestId('decoder-submit-button').click()
    for (const field of ['host', 'user', 'password', 'name']) {
      await expect(page.getByText('Database ' + field + ' is mandatory', {exact: true})).toBeVisible()
    }
  })

  test('should validate trigger code range', async ({ page }) => {
    await page.getByLabel('Trigger code 1').fill('-1')
    await page.getByTestId('decoder-submit-button').click()
    await expect(page.getByText('The trigger code must be positive')).toBeVisible()
  })

  test('should validate external trigger range', async ({ page }) => {
    await page.getByLabel('External trigger').fill('-1')
    await page.getByTestId('decoder-submit-button').click()
    await expect(page.getByText('The channel number must be positive')).toBeVisible()
  })

  test('should submit valid decoder configuration', async ({ page }) => {
    await fillValidConfig(page)
    const submitted = page.waitForRequest(update)
    await page.getByTestId('decoder-submit-button').click()
    expect((await submitted).postDataJSON().configuration).toMatchObject({
      extTrigger: 1, trgCode1: 100, trgCode2: 200, dbName: 'test_db',
    })
    await expect(page.getByTestId('alert-success')).toContainText('Updated successfully')
  })

  test('should handle form submission error', async ({ page }) => {
    await page.route(update, route =>
      route.fulfill({status: 503, json: {code: 'unavailable', message: 'Save failed'}}))
    await fillValidConfig(page)
    await page.getByTestId('decoder-submit-button').click()
    await expect(page.getByTestId('alert-error').filter({hasText: 'Save failed'})).toBeVisible()
  })

  test('should toggle checkboxes correctly', async ({ page }) => {
    const readPmts = page.getByLabel('Read PMTs')
    await readPmts.check()
    await expect(readPmts).toBeChecked()
    await readPmts.uncheck()
    await expect(readPmts).not.toBeChecked()
  })

  test('should update compression settings', async ({ page }) => {
    await fillValidConfig(page)
    await page.locator('#decoder-blosc-algorithm').selectOption('zstd')
    await page.locator('#decoder-compression-level').fill('7')
    await page.locator('#decoder-bit-shuffle').selectOption('byte-shuffle')
    const submitted = page.waitForRequest(update)
    await page.getByTestId('decoder-submit-button').click()
    expect((await submitted).postDataJSON().configuration).toMatchObject({
      bloscAlgorithm: 'zstd', compressionLevel: 7, bitShuffle: 'byte-shuffle',
    })
    await expect(page.getByTestId('alert-success')).toContainText('Updated successfully')
  })
})
