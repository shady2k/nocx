import { expect } from '@playwright/test'
import { promptReady, runPaletteCommand, test } from './harness'

test('C4b keeps inspector navigation reachable in a short, narrow window', async ({ page }) => {
  await page.setViewportSize({ width: 1440, height: 900 })
  await page.goto('/')
  await promptReady(page)
  const morePanels = page.getByRole('button', { name: 'Panels', exact: true })
  const toggle = page.getByRole('button', { name: 'Toggle inspector sidebar' })
  const context = page.getByRole('toolbar', { name: 'Workspace context and tools' })
  const menu = page.getByRole('menu')
  await expect(page.locator('#activitybar')).toHaveCount(0)
  await expect(context.getByRole('button', { name: 'Services', exact: true })).toBeVisible()
  await morePanels.click()
  await expect(menu.getByRole('menuitem', { name: /^Notifications(?: · \d+)?$/ })).toBeVisible()
  await expect(menu.getByRole('menuitem', { name: /^Operations(?: · \d+)?$/ })).toBeVisible()
  await expect(menu.getByRole('menuitem', { name: 'Notes', exact: true })).toBeVisible()
  await menu.getByRole('menuitem', { name: 'Notifications' }).click()
  await expect(page.locator('#sidebar')).toBeVisible()
  await expect(
    page.locator('#sidebar').getByRole('heading', { name: 'Notifications' }),
  ).toBeVisible()

  await page.setViewportSize({ width: 640, height: 320 })
  for (const control of [toggle, morePanels, page.getByRole('button', { name: 'Commands' })]) {
    await expect(control).toBeVisible()
    const box = await control.boundingBox()
    expect(box).not.toBeNull()
    expect(box!.x).toBeGreaterThanOrEqual(0)
    expect(box!.x + box!.width).toBeLessThanOrEqual(640)
  }
  await expect(context.getByRole('button', { name: 'Services', exact: true })).toHaveCount(0)
  await context.getByRole('button', { name: 'More', exact: true }).click()
  await expect(menu.getByRole('menuitem', { name: 'Services' })).toBeVisible()
  await page.keyboard.press('Escape')
  await expect(menu).toHaveCount(0)
  await morePanels.click()
  await menu.getByRole('menuitem', { name: 'Operations' }).click()
  await expect(page.locator('#sidebar').getByRole('heading', { name: 'Operations' })).toBeVisible()
  await toggle.click()
  await expect(page.locator('#sidebar')).toBeHidden()
  await runPaletteCommand(page, 'Customize rail…')
  await expect(page.getByRole('dialog', { name: 'Customize right rail' })).toBeVisible()
})
