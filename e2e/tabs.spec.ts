import { appReadyForInput, test, expect } from './harness'

// Regression guard for the layout regression fixed in 2314a2a: the gutter no
// longer overrides pane.style.position, so multiple tabs don't collapse the
// layout. This test proves that adding a second tab leaves both tabs visible
// and the terminal pane intact.

test('adding a second tab preserves layout with both tabs visible', async ({ page }) => {
  await page.goto('/')

  // Wait for the initial tab to populate its title (session is ready).
  await expect(page.locator('.nocx-tab-title').first()).not.toHaveText('', { timeout: 10_000 })
  await appReadyForInput(page)
  await expect(page.locator('.nocx-tab')).toHaveCount(1)

  // Click the + button to add a second tab.
  await page.locator('[aria-label="New tab"]').click()

  // Both tabs must be present and visible.
  await expect(page.locator('.nocx-tab')).toHaveCount(2)
  const tabs = page.locator('.nocx-tab')
  await expect(tabs.nth(0)).toBeVisible()
  await expect(tabs.nth(1)).toBeVisible()

  // The active pane must still exist — the layout didn't collapse.
  const pane = page.locator('.pane.active')
  await expect(pane).toBeVisible()

  // The active pane has a non-null bounding box (not zero-area).
  const box = await pane.boundingBox()
  expect(box).not.toBeNull()
  expect(box!.width).toBeGreaterThan(0)
  expect(box!.height).toBeGreaterThan(0)
})

const TAB = '.nocx-tab'

test('horizontal labels all start in the same column, left of centre', async ({ page }) => {
  await page.goto('/')
  await appReadyForInput(page)
  await expect(page.locator('#tabbar')).toHaveClass(/tabbar/)

  // THE HORIZONTAL LABEL IS LEFT-ALIGNED TOO, and this test used to assert
  // the opposite — "well past 40px from the tab's left edge (centered text
  // in a 200px tab)". Centring was withdrawn deliberately, with the reason
  // written where the rule is (styles/components/tab.css): "A centred label
  // starts at a different x in every tab, so reading the strip means
  // saccading to a new position per tab instead of running the eye down one
  // column — and with width now following content, the starting positions
  // were about to become arbitrary as well."
  //
  // So the assertion is the promise that replaced it: ONE COLUMN. It is the
  // stronger check of the two — a fixed offset can be satisfied by a single
  // tab, while "every tab agrees" is a claim about the strip — and it is
  // what a reader actually gets.
  await page.locator('[aria-label="New tab"]').click()
  await expect(page.locator(TAB)).toHaveCount(2, { timeout: 15_000 })

  const offsets: number[] = []
  for (const tab of await page.locator(TAB).all()) {
    const tabBox = await tab.boundingBox()
    const titleBox = await tab.locator('.nocx-tab-title').boundingBox()
    expect(tabBox).not.toBeNull()
    expect(titleBox).not.toBeNull()
    offsets.push(titleBox!.x - tabBox!.x)
  }

  expect(offsets.length).toBeGreaterThanOrEqual(2)
  // The label clears the index digit and nothing else: tab padding plus the
  // label's 20px left margin. Left of centre in any tab the strip draws.
  for (const offset of offsets) {
    expect(offset).toBeLessThan(60)
  }
  // …and every tab agrees, to the pixel.
  for (const offset of offsets) {
    expect(Math.abs(offset - offsets[0])).toBeLessThanOrEqual(1)
  }
})
