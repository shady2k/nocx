import { expect, promptReady, test } from './harness'

test('a long-running command indicates progress in discrete steps and respects reduced motion', async ({
  page,
}) => {
  await page.emulateMedia({ reducedMotion: 'no-preference' })
  await page.goto('/')
  await promptReady(page)
  // Open a second tab first, so the pane that runs the command is the one
  // that goes behind another tab.
  await page.keyboard.press('Control+t')
  await expect(page.locator('.nocx-tab')).toHaveCount(2)
  await promptReady(page)
  await page.getByRole('tab').first().click()
  await promptReady(page)
  await page.keyboard.type('cat')
  await page.keyboard.press('Enter')
  const spinner = page.getByRole('status', { name: 'Running', includeHidden: true })
  try {
    await expect(spinner).toBeVisible()
    await expect(spinner).toHaveCSS('animation-name', 'ui-spin')
    await expect(spinner).toHaveCSS('animation-timing-function', /^steps\(8(, end)?\)$/)
    // A hidden pane keeps its running block mounted: the ring stops animating
    // there, then runs again when the tab comes back to the front.
    await page.getByRole('tab').nth(1).click()
    await promptReady(page)
    await expect(spinner).toBeHidden()
    await expect(spinner).toHaveCSS('animation-name', 'none')
    await page.getByRole('tab').first().click()
    await expect(spinner).toBeVisible()
    await expect(spinner).toHaveCSS('animation-name', 'ui-spin')
    await page.emulateMedia({ reducedMotion: 'reduce' })
    await expect(spinner).toHaveCSS('animation-name', 'none')
    await expect(spinner).toBeVisible()
  } finally {
    await page.getByRole('grid', { name: 'Terminal output' }).click()
    await page.keyboard.press('Control+c')
  }
  await promptReady(page)
  await expect(spinner).toHaveCount(0)
})
