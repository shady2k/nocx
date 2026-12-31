/** A transient toast must not cover the persistent Settings control. */
import { appReadyForInput, test, expect, promptReady } from './harness'
import { createRepo, cleanupRepo, shellQuote } from './git-fixture'

const TAB_TITLE = '.nocx-tab-title'
const VIEW_GIT = '.shell-context-bar button:has-text("Git")'
const BRANCH = '[data-testid="git-branch"]'
const COPY_BRANCH = '[data-testid="git-copy-branch"]'
const TOAST = '.ui-toast'
const SETTINGS = '#tabbar button[aria-label="Settings"]'

test('a toast does not cover shell navigation (nocx-nbxm6)', async ({ page }) => {
  const repo = createRepo({ file: 'a.txt' })
  try {
    await page.goto('/')
    await appReadyForInput(page)
    // A NON-EMPTY TAB TITLE IS NOT READINESS TO TYPE. It says the pane exists;
    // it says nothing about which element has the keyboard, so keystrokes sent
    // on the strength of it can land before the editor is focused and lose
    // their leading characters. That is what failed here: `cd <repo>` arrived
    // as `t-e2e-dNwLvP`, the shell ran the remains as a command, the cwd never
    // changed, and the wait below timed out against a title that was still the
    // home directory (nocx-b0k9a's sibling — a spec asserting a state the app
    // never promised). promptReady is the question actually being asked, and
    // it is what every other spec that types a `cd` already uses.
    await promptReady(page)

    // Park the shell in the repo — OSC 7 makes the cwd verified, and the tab
    // title is the frontend's own word that it processed it.
    await page.keyboard.type(`cd ${shellQuote(repo.root)}`)
    await page.keyboard.press('Enter')
    await expect(page.locator(TAB_TITLE).first()).toContainText(repo.basename, { timeout: 20_000 })

    await page.locator(VIEW_GIT).click()
    await expect(page.locator(BRANCH)).toBeVisible({ timeout: 20_000 })

    await page.locator(COPY_BRANCH).click()
    const toast = page.locator(TOAST).first()
    await expect(toast).toBeVisible({ timeout: 10_000 })

    const toastBox = await toast.boundingBox()
    const settingsBox = await page.locator(SETTINGS).boundingBox()
    expect(toastBox).not.toBeNull()
    expect(settingsBox).not.toBeNull()

    expect(toastBox!.y).toBeGreaterThanOrEqual(settingsBox!.y + settingsBox!.height)
  } finally {
    cleanupRepo(repo)
  }
})
