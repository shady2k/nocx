import {
  test,
  expect,
  promptReady,
  showSidebarView,
  openPanelFromC4b,
  runPaletteCommand,
} from './harness'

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
  await expect(page.getByRole('button', { name: /^Commands/ })).toBeVisible()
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
  await page.keyboard.press('ControlOrMeta+k')
  await page.locator('.quick-connect__search input').fill('Settings')
  await expect(page.getByRole('option', { name: 'Settings Command', exact: true })).toBeVisible()
  await page.keyboard.press('Enter')
  await expect(page.locator('.ui-grouped-nav')).toBeVisible()
})

test('the Panels menu only offers enabled panels and opens the selected inspector', async ({
  page,
}) => {
  await page.goto('/')
  await promptReady(page)
  const panels = page.getByRole('button', { name: 'Panels', exact: true })
  const menu = page.getByRole('menu')
  const dialog = page.getByRole('dialog', { name: 'Customize right rail' })
  const panel = page.locator('#sidebar')
  try {
    await runPaletteCommand(page, 'Customize rail…')
    for (const toggle of await dialog.getByRole('switch').all()) await toggle.uncheck()
    await dialog.getByRole('button', { name: 'Save', exact: true }).click()

    await panels.click()
    await expect(menu.locator('[data-item-id="notes"]')).toHaveCount(0)
    await expect(menu.locator('[data-item-id="notifications"]')).toHaveCount(0)
    await page.keyboard.press('Escape')
    await runPaletteCommand(page, 'Customize rail…')
    await dialog.locator('[data-rail-row="notes"]').getByRole('switch').check()
    await dialog.getByRole('button', { name: 'Save', exact: true }).click()

    await openPanelFromC4b(page, 'notes')
    await expect(panel).toBeVisible()
    await expect(panel).toHaveAttribute('data-active-view', 'notes')
  } finally {
    if (await menu.isVisible()) await page.keyboard.press('Escape')
    if (!(await dialog.isVisible())) await runPaletteCommand(page, 'Customize rail…')
    const reset = dialog.getByRole('button', { name: 'Reset to default' })
    if (await reset.isEnabled()) await reset.click()
    await dialog.getByRole('button', { name: 'Save', exact: true }).click()
  }
})
