import { DEFAULT_TERRAIN } from '../frontend/src/pets/terrain'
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

test('a pet lands on terminal terrain after a finished command', async ({ page }) => {
  await page.goto('/')
  await promptReady(page)
  await enablePets(await resolveBackend(page))

  const layer = page.locator(LAYER)
  const world = layer.locator('.pet-world')
  await expect(world).toBeVisible()
  await run(page, 'echo hello')
  await expect(page.locator(BLOCK).first()).toBeVisible()
  // A reaction owed in mid-air is delivered on landing.
  await expect(layer).toHaveAttribute('data-answer', 'meow', { timeout: 20_000 })

  // The world carries the physics position. The sprite rotates and squashes
  // inside it, so its bounding box need not touch the supporting edge.
  await expect
    .poll(() =>
      world.evaluate((el, floorInset) => {
        const feet = el.getBoundingClientRect().bottom
        const edges = [
          ...document.querySelectorAll(
            '.tabbar, .pane.active .cmd-block, .pane.active .cmd-block .ui-meta, .pane.active .cmd-block .ui-prompt-context',
          ),
        ].map((ledge) => {
          const rect = ledge.getBoundingClientRect()
          return ledge.matches('.tabbar') ? rect.bottom : rect.top
        })
        const floor = el.parentElement!.getBoundingClientRect().bottom
        const composer = document
          .querySelector('.pane.active .nocx-editor')
          ?.getBoundingClientRect()
        // On a short transcript there can also be a clear sill above the
        // composer. The input itself is never a landing surface.
        edges.push(composer?.height ? Math.min(floor, composer.top - floorInset) : floor)
        return Math.min(...edges.map((edge) => Math.abs(feet - edge)))
      }, DEFAULT_TERRAIN.inset),
    )
    .toBeLessThan(2)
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
