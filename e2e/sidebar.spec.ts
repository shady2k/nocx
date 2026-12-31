import { test, expect, promptReady, showSidebarView } from './harness'

test('the shell separates panel navigation from terminal actions', async ({ page }) => {
  await page.goto('/')
  await promptReady(page)
  const toolbar = page.getByRole('toolbar', { name: 'Workspace context and tools' })
  await expect(toolbar.getByRole('button', { name: 'Files', exact: true })).toBeVisible()
  const panels = page.getByRole('button', { name: 'Panels', exact: true })
  await panels.click()
  const menu = page.getByRole('menu')
  for (const id of ['notifications', 'operations', 'notes', 'files']) {
    const item = menu.locator(`[data-item-id="${id}"]`)
    await expect(item).toHaveCount(1)
    await expect(item).toBeVisible()
  }
  await expect(menu.getByRole('menuitem', { name: 'Settings', exact: true })).toHaveCount(0)
  await page.keyboard.press('Escape')
  await expect(page.getByRole('button', { name: 'Settings', exact: true })).toBeVisible()
})

test('the inspector toggle collapses and restores the selected view', async ({ page }) => {
  await page.goto('/')
  await promptReady(page)
  await showSidebarView(page, 'files')
  const panel = page.locator('#sidebar')
  const toggle = page.getByRole('button', { name: 'Toggle inspector sidebar', exact: true })
  await toggle.click()
  await expect(panel).toHaveClass(/collapsed/)
  await toggle.click()
  await expect(panel).toBeVisible()
  await expect(panel).toHaveAttribute('data-active-view', 'files')
})

test('Settings can be reached and opened with the keyboard', async ({ page }) => {
  await page.goto('/')
  await promptReady(page)
  const settings = page.getByRole('button', { name: 'Settings', exact: true })
  await expect(settings).not.toHaveAttribute('tabindex', '-1')
  await settings.focus()
  await expect(settings).toBeFocused()
  await page.keyboard.press('Enter')
  await expect(page.locator('.ui-grouped-nav')).toBeVisible()
})
