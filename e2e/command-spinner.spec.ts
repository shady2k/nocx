import { expect, promptReady, test } from './harness'

test('a long-running command indicates progress in discrete steps and respects reduced motion', async ({
  page,
}) => {
  await page.emulateMedia({ reducedMotion: 'no-preference' })
  await page.goto('/')
  await promptReady(page)
  await page.keyboard.type('cat')
  await page.keyboard.press('Enter')
  const spinner = page.locator('.pane.active .cmd-header[data-variant="running"] .ui-spinner')
  try {
    await expect(spinner).toBeVisible()
    await expect(spinner).toHaveCSS('animation-name', 'ui-spin')
    await expect(spinner).toHaveCSS('animation-timing-function', /^steps\(8(, end)?\)$/)
    await page.keyboard.press('Control+t')
    await expect(page.locator('.nocx-tab')).toHaveCount(2)
    await promptReady(page)
    const background = page.locator(
      '.pane:not(.active) .cmd-header[data-variant="running"] .ui-spinner',
    )
    await expect(background).toHaveCSS('animation-name', 'none')
    await page.locator('.nocx-tab-title').first().click()
    await expect(spinner).toBeVisible()
    await expect(spinner).toHaveCSS('animation-name', 'ui-spin')
    await page.emulateMedia({ reducedMotion: 'reduce' })
    await expect(spinner).toHaveCSS('animation-name', 'none')
    await expect(spinner).toBeVisible()
  } finally {
    await page.keyboard.press('Control+c')
  }
  await promptReady(page)
  await expect(spinner).toHaveCount(0)
})
