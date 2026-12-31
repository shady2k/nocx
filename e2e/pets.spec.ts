import { test, expect, promptReady, settingsReady, enablePets, resolveBackend } from './harness'

// The pet, end to end (nocx-q4qeh.1).
//
// jsdom cannot see any of this: there is no layout, so no block has a top
// edge to stand on, and the animal's whole existence is geometry over a real
// scrollback. What the unit tests prove is that the rules are right; what
// this proves is that a person gets a pet.
//
// The layer is the WINDOW's, not a pane's: one animal, over the whole shell,
// so switching tabs does not make it vanish and reappear.
//
// Assertions read `data-answer` / `data-doing` / `data-mood` / `data-watching`
// on the layer, not the sprite's background image. The image pins the PACK —
// rename a sheet, give a clip a second take, and every assertion breaks with
// nothing wrong. The attributes name the behaviour, which is the feature's
// own vocabulary, and it is what the feature owes.

const LAYER = '.pet-layer'
const SPRITE = '.pet-sprite'
const BLOCK = '.pane.active .cmd-block'

/** A command that takes seconds using shell builtins only — the stand's PATH
 *  is not guaranteed to carry coreutils, and `sleep` is not present on every
 *  machine this suite runs on. */
const SLOW = 'for ((i=0;i<20000000;i++)); do :; done'

async function run(page: import('./harness').Page, command: string): Promise<void> {
  await page.keyboard.type(command)
  await page.keyboard.press('Enter')
}

test('a pet arrives and stands on a finished command block', async ({ page }) => {
  await page.goto('/')
  await promptReady(page)
  await enablePets(await resolveBackend(page))

  await expect(page.locator(LAYER)).toBeAttached()
  await run(page, 'echo hello')
  await expect(page.locator(BLOCK).first()).toBeVisible()

  // It falls in from above and comes to rest. Waiting on the state, never on
  // a duration: the animal is on the ground when it stops falling.
  await expect
    .poll(async () => (await page.locator(LAYER).getAttribute('data-doing')) ?? '', {
      timeout: 15_000,
    })
    .not.toContain('fall')

  // Its feet are on something the terminal drew, not floating in the middle
  // of the pane.
  const feet = await page.locator(SPRITE).evaluate((el) => el.getBoundingClientRect().bottom)
  // THE SURFACES ARE THE ANIMAL'S OWN TERRAIN, not a subset that happens to
  // line up. They are the ledges the overlay declares (pets/overlay.ts
  // DEFAULT_LEDGES): the tab strip is stood UNDER — its underside is the
  // shelf — and a block, the meta it wears and its where-line are stood ON.
  //
  // Measured 2026-11-08 (nocx-djx1u): the animal comes to rest on the tab
  // strip's underside, at y 44, and this probe passed before only because the
  // scrollback's own top edge was also at 44 — the pane's four-side margin
  // moved that edge to 68 and took the coincidence with it. The pet's
  // placement was right both times: it reads each ledge's live box on every
  // sweep, so it followed the block's new column and margins without being
  // told. What was wrong was the probe's idea of what counts as ground.
  const surfaces = await page
    .locator(
      '.tabbar, .pane.active .cmd-block, .pane.active .cmd-block .ui-meta, .pane.active .cmd-block .ui-prompt-context',
    )
    .evaluateAll((els) =>
      els.map((el) => {
        const rect = el.getBoundingClientRect()
        return el.classList.contains('tabbar') ? rect.bottom : rect.top
      }),
    )
  const standsOnSomething = surfaces.some((edge) => Math.abs(feet - edge) < 2)
  expect(standsOnSomething).toBe(true)
})

test('a command that succeeds is answered, and one that fails is answered differently', async ({
  page,
}) => {
  await page.goto('/')
  await promptReady(page)
  await enablePets(await resolveBackend(page))

  // `data-answer`, not `data-doing`. The reaction is a blink — four frames of
  // a once drawing — and one owed from mid-air is not given until the animal
  // lands, so a poll on `data-doing` is sampling for something that may be
  // over between two samples. It failed exactly that way in CI on webkit
  // (PR #188): "Expected substring: meow / Received string: idle/groom", on a
  // branch touching no pets code, while chromium passed the same commit. What
  // the feature owes a person is that the command they ran was ANSWERED, and
  // `data-answer` is the answer the pet gave, which does not expire with the
  // drawing that delivered it.
  await run(page, 'echo hello')
  await expect
    .poll(async () => (await page.locator(LAYER).getAttribute('data-answer')) ?? '', {
      timeout: 20_000,
    })
    .toBe('meow')
  await expect(page.locator(LAYER)).toHaveAttribute('data-mood', 'pleased')

  // `false` rather than `exit 3`: exiting is the SHELL leaving, which ends the
  // session and freezes no block at all.
  await run(page, 'false')
  await expect
    .poll(async () => (await page.locator(LAYER).getAttribute('data-answer')) ?? '', {
      timeout: 20_000,
    })
    .toBe('scratch')
  await expect(page.locator(LAYER)).toHaveAttribute('data-mood', 'worried')
})

test('while a command is running the pet settles down and watches it', async ({ page }) => {
  await page.goto('/')
  await promptReady(page)
  await enablePets(await resolveBackend(page))

  await run(page, SLOW)

  // Watching is the state, and it lasts as long as the command does.
  await expect
    .poll(async () => (await page.locator(LAYER).getAttribute('data-watching')) ?? '', {
      timeout: 20_000,
    })
    .toBe('shell')

  // And it does not wander off or doze while it waits: the watching menu has
  // no running and no sleeping in it, whatever the mood.
  for (let i = 0; i < 12; i++) {
    const doing = (await page.locator(LAYER).getAttribute('data-doing')) ?? ''
    if ((await page.locator(LAYER).getAttribute('data-watching')) !== 'shell') break
    expect(doing).not.toContain('run')
    expect(doing).not.toContain('sleep')
    await page.waitForTimeout(250)
  }
})

test('the pet is off by default and follows the Settings toggle', async ({ page }) => {
  await page.goto('/')
  await promptReady(page)
  await expect(page.locator(LAYER)).toHaveCount(0)

  await page.keyboard.press('ControlOrMeta+,')
  await settingsReady(page)
  // The rail renders one section at a time, so the row does not exist until
  // its section is chosen.
  await page.getByText('Pets', { exact: false }).first().click()
  const toggle = page.locator('[data-key="pets.enabled"] input[type="checkbox"]')
  await expect(toggle).not.toBeChecked()
  await toggle.check()
  await expect(page.locator(LAYER)).toBeAttached()

  await toggle.uncheck()
  // Off means gone from the document, not merely hidden: a decoration
  // somebody declined should not go on running behind a display:none.
  await expect(page.locator('.pet-layer')).toHaveCount(0)

  await toggle.check()
  await expect(page.locator('.pet-layer').first()).toBeAttached()
})

test('the pet belongs to the window, not to a tab', async ({ page }) => {
  await page.goto('/')
  await promptReady(page)
  await enablePets(await resolveBackend(page))
  await expect(page.locator(LAYER)).toHaveCount(1)

  // It hangs from the application shell, above the panes, so a tab that goes
  // away cannot take it with it.
  await expect(page.locator('#app > .pet-layer')).toBeAttached()

  await page.keyboard.press('Control+t')
  await expect(page.locator('.nocx-tab')).toHaveCount(2)
  await promptReady(page)

  // Still exactly one, still the window's.
  await expect(page.locator(LAYER)).toHaveCount(1)
  await expect(page.locator(SPRITE)).toBeAttached()
})
