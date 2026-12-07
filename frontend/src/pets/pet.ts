// What the pet is doing, and why (nocx-q4qeh.1).
//
// Four axes, deliberately separate:
//
//   locomotion — where the body is: idle, walking, running, falling.
//   mood       — how the last command went. Decays back to calm.
//   activity   — what it is busy with when not going anywhere.
//   phase      — the short physical transition between settled behaviours:
//                bracing, takeoff, landing, turning or getting up.
//
// Folding them into one enum is the obvious move and it is wrong: it
// multiplies out into happy-walk, sad-walk, happy-climb and so on, and every
// new mood doubles the machine. A phase is similarly orthogonal: it changes
// how the body gets from one state to another without changing what the
// animal is doing, so collapsing it would multiply every locomotion and mood.
//
// Everything below is pure. Time arrives as `dt`, chance arrives as `rng`;
// there is no clock and no Math.random, so a test can run a thousand seconds
// of pet in a millisecond and get the same answer every time.

import type { Ledge } from './terrain'
import { isLedgeUsable, ledgeAbove, ledgeById, ledgeCrossed } from './terrain'

type ClipPause = number | readonly [number, number]
export type ClipMode = 'loop' | 'once' | 'transition'

/** Timing data copied from the loaded drawing, not a pack dependency. */
interface ClipTiming {
  readonly mode: ClipMode
  readonly duration: number
  readonly pause: ClipPause
}

interface ClipState {
  /** Elapsed time within the current drawing cycle. */
  readonly elapsed: number
  /** Pause selected for the current loop cycle. */
  readonly pause: number
  /** Number of completed drawing cycles for this behaviour. */
  readonly cycle: number
}

const EMPTY_CLIP: ClipState = { elapsed: 0, pause: 0, cycle: 0 }

/**
 * The pure state machine receives this as data. Passing the logical state
 * maps keeps `pet.ts` independent of pack loading; passing a pack or a
 * clip-selector function would make this module own rendering policy.
 */
export interface PetTiming {
  readonly fps: number
  readonly locomotion: Readonly<Record<Locomotion, ClipTiming>>
  readonly activity: Readonly<Record<Exclude<Activity, 'none'>, ClipTiming>>
  readonly strides: Readonly<{ walk: number; run: number }>
}

export type Locomotion = 'idle' | 'walk' | 'run' | 'fall'
type MotionPhase = 'none' | 'anticipate' | 'takeoff' | 'land' | 'turn' | 'getup'
type Mood = 'calm' | 'pleased' | 'worried' | 'tired'
export type Activity = 'none' | 'sit' | 'groom' | 'stretch' | 'lie' | 'scratch' | 'meow' | 'sleep'

/** How a finished command reaches the pet.
 *
 *  The block's own three settled states, no more: 'entered' (an environment
 *  opened) and an abandoned attempt both arrive as 'unknown', because neither
 *  is a verdict on the command. A fourth value for "interrupted" was written
 *  first and removed — no freeze path produces one, and a branch nothing can
 *  reach is a claim the tests cannot check. */
export type Outcome = 'success' | 'failure' | 'unknown'

/** Who ran the command.
 *
 *  Mirrors CommandAuthor without importing it, for the reason Outcome gives:
 *  the pet must not depend on the ledger's module (AD-8). The author is
 *  minted at submit and never derived afterwards, so the animal is reacting
 *  to a fact rather than to a guess about whose work it watched. */
export type Author = 'shell' | 'agent'

export interface Pet {
  /** The ledge underfoot, by identity. Null while falling. */
  readonly ledgeId: string | null
  readonly x: number
  readonly y: number
  readonly dir: 1 | -1
  /** Signed horizontal speed, px/s; direction changes brake through zero. */
  readonly vx: number
  readonly locomotion: Locomotion
  readonly mood: Mood
  /** The two most recent chosen occupations, newest first. */
  readonly recentBehaviors: readonly string[]
  /** Ages of noticeable autonomous events inside the rolling minute. */
  readonly noticeableAges: readonly number[]
  /** The state-machine-owned clock consumed by the painter. */
  readonly clip: ClipState
  readonly activity: Activity
  /** Seconds left of the current occupation. */
  readonly hold: number
  /** The short transition layered over the ordinary behaviour axes. */
  readonly phase: MotionPhase
  /** Seconds left in the current motion phase. */
  readonly phaseHold: number
  /** Total duration of the current phase, for progress-based painting. */
  readonly phaseDuration: number
  /** Whether a turn has already crossed its midpoint. */
  readonly phaseTurned: boolean
  /** Seconds left before the mood decays to calm. */
  readonly moodHold: number
  /** Seconds spent doing nothing in particular — the road to sleep. */
  readonly boredom: number
  /** Seconds since the last human activity event. Separate from pet boredom. */
  readonly humanIdle: number
  /** Whether human inactivity has crossed the return threshold. */
  readonly humanAway: boolean
  /** Seconds until the next swept landing, while descending; null otherwise. */
  readonly landingIn: number | null
  /** The ledge or FLOOR_ID the predicted landing will reach. */
  readonly landingTarget: string | null
  /** Downward speed, px/s. Only meaningful while falling. */
  readonly vy: number
  /** Whether the current activity is an ANSWER to a finished command rather
   * than something the animal chose. Only these are protected from being cut
   * short: an ordinary occupation may be interrupted freely. */
  readonly reacting: boolean
  /** The answer the animal actually GAVE to the last finished command, and
   * null before the first one.
   *
   * A reaction is a blink — a once drawing about a second long — so the fact
   * that the pet answered at all is unobservable a moment later, and the only
   * durable trace was the mood, which is coarser than the answer (`meow` and
   * `stretch` are both `pleased`). This is the record of the answer itself,
   * and it outlives the drawing that delivered it. */
  readonly answered: Activity | null
  /** An answer the animal owes but could not give, because it was in the air
   * when the verdict arrived.
   *
   * A falling pet is not interrupted, so without this the answer to a command
   * that finishes mid-fall is simply lost — and a fall is exactly what the
   * animal is doing in the seconds after it arrives, which is when the first
   * command of a session finishes. It is paid the moment the feet are down. */
  readonly owed: Activity | null
  /** Whose command is running right now, or null when nothing is.
   *
   * Not a fourth axis and not a mood: it does not colour the animal, it
   * narrows what the animal is willing to do. A pet that wandered off mid
   * build is a pet that is not watching, and watching is the whole reason it
   * lives in a terminal rather than on a desktop. */
  readonly attending: Author | null
  /** The last pointer sample and the derived encounter history. */
  readonly pointer: { readonly x: number; readonly y: number } | null
  readonly pointerSpeed: number
  readonly pointerApproach: number
  readonly pointerStill: number
  readonly pointerNear: boolean
  readonly pointerAlarmed: boolean
  /** The pet is holding its blocked-edge response until alarm clears. */
  readonly pointerCornered: boolean
  /** Sign of the latest non-zero horizontal pointer movement. */
  readonly pointerMotion: -1 | 0 | 1
  /** Ages of recent horizontal direction changes, newest first. */
  readonly pointerTurnAges: readonly number[]
  /** Ages of recent petting gestures; the event age owns cooling time. */
  readonly pettingAges: readonly number[]
  /** Cooling window chosen for the current petting event, in seconds. */
  readonly pettingWindow: number
  /** Number of recent calm encounters, with a short grace period. */
  readonly pointerCalm: number
  readonly pointerCalmHold: number
  /** Elapsed time and one-shot milestones for the current command. */
  readonly attendingFor: number
  readonly vigilStage: number
}

export interface PetTuning {
  readonly walkSpeed: number
  readonly runSpeed: number
  readonly gravity: number
  readonly maxFall: number
  /** Doing nothing for this long sends the pet to sleep. */
  readonly sleepAfter: number
  /** Minimum attention interval between choices while a command runs.
   *  This is not a clip length; reactions use their drawing's duration. */
  readonly reactionHold: number
  /** Seconds to linearly accelerate or brake a gait. */
  readonly gaitRamp: number
  /** How long a mood lasts before it decays back to calm. */
  readonly moodHold: number
  /** How far up the animal can reach, in pixels.
   *
   *  A DISTANCE rather than a launch speed, because the jump is aimed: the
   *  speed is computed from the ledge it is jumping to, so a shelf just
   *  overhead gets a hop and one two blocks up gets a leap. A single launch
   *  speed makes every jump the same height, which is both uglier and
   *  either too weak to leave the floor or too strong for a chip. */
  readonly jumpReach: number
  /** How close the pointer may come before the animal moves away, in pixels.
   *
   *  A cat that lets you put the cursor through it is a sticker. This is the
   *  one way a person touches the pet at all — the layer takes no clicks by
   *  design — so it is also what makes it feel present rather than painted
   *  on. */
  readonly fleeRadius: number
  /** Chance, at the end of a ledge, of stepping off it instead of turning
   *  round. This is what makes the terminal a landscape rather than a set of
   *  separate shelves: without it the animal walks one edge for ever, and a
   *  pet that never explores reads as a decoration stuck to the screen. */
  readonly stepOff: number
}

export const DEFAULT_TUNING: PetTuning = {
  walkSpeed: 26,
  runSpeed: 78,
  gravity: 900,
  maxFall: 900,
  sleepAfter: 45,
  reactionHold: 1.4,
  gaitRamp: 0.18,
  moodHold: 12,
  stepOff: 0.4,
  fleeRadius: 70,
  jumpReach: 240,
}

export function newPet(x: number, y: number): Pet {
  return {
    ledgeId: null,
    x,
    y,
    dir: 1,
    vx: 0,
    locomotion: 'fall',
    mood: 'calm',
    pointer: null,
    pointerSpeed: 0,
    pointerApproach: 0,
    pointerStill: 0,
    pointerNear: false,
    pointerAlarmed: false,
    pointerCornered: false,
    pointerCalm: 0,
    pointerMotion: 0,
    pointerTurnAges: [],
    pettingAges: [],
    pettingWindow: 0,
    pointerCalmHold: 0,
    attendingFor: 0,
    vigilStage: 0,
    recentBehaviors: [],
    noticeableAges: [],
    clip: EMPTY_CLIP,
    activity: 'none',
    hold: 0,
    phase: 'none',
    phaseHold: 0,
    phaseDuration: 0,
    phaseTurned: false,
    moodHold: 0,
    boredom: 0,
    humanIdle: 0,
    humanAway: false,
    landingIn: null,
    landingTarget: null,
    vy: 0,
    reacting: false,
    answered: null,
    owed: null,
    attending: null,
  }
}

// ── Reacting to a command ──────────────────────────────────────────────────

const MOOD_OF: Record<Outcome, Mood> = {
  success: 'pleased',
  failure: 'worried',
  unknown: 'calm',
}

/** What the animal does about an outcome, per author.
 *
 *  The two lanes read differently on purpose. Your command is addressed to
 *  the cat as much as to the shell — it meows back. The assistant's is work
 *  it merely watched, so the answer is quieter: a stretch for a good one, and
 *  lying down rather than fretting for a bad one, because an agent failing is
 *  not the person failing and a pet that scolded them for it would be wrong
 *  about who did what. */
const REACTION_OF: Record<Author, Record<Outcome, Activity>> = {
  shell: { success: 'meow', failure: 'scratch', unknown: 'sit' },
  agent: { success: 'stretch', failure: 'lie', unknown: 'sit' },
}

function timingFor(timing: PetTiming, locomotion: Locomotion, activity: Activity): ClipTiming {
  return locomotion === 'idle' && activity !== 'none'
    ? timing.activity[activity]
    : timing.locomotion[locomotion]
}

/** Resolve a behaviour lifetime at its one owner.
 *
 * Reactions let a once drawing finish before they can be replaced. An
 * occupation is the animal's own decision, so its menu hold wins regardless
 * of the drawing mode; the step keeps it until the current cycle closes. */
function chosenHold(
  choice: Pick<Choice, 'locomotion' | 'activity' | 'hold'>,
  timing: PetTiming,
  kind: 'reaction' | 'occupation' = 'occupation',
): number {
  const clip = timingFor(timing, choice.locomotion, choice.activity)
  return kind === 'reaction' && clip.mode === 'once' ? clip.duration : choice.hold
}

function approach(
  current: number,
  target: number,
  dt: number,
  ramp: number,
  reference = 0,
): number {
  if (current === target) return target
  const change =
    (Math.max(Math.abs(current), Math.abs(target), reference) / Math.max(0.1, ramp)) * dt
  if (Math.abs(target - current) <= change) return target
  return current + Math.sign(target - current) * change
}

/** How fast this gait travels, in display pixels per second. */
function gaitSpeed(locomotion: Locomotion, timing: PetTiming, scale: number): number {
  if (locomotion === 'walk') return (timing.strides.walk / timing.locomotion.walk.duration) * scale
  if (locomotion === 'run') return (timing.strides.run / timing.locomotion.run.duration) * scale
  return 0
}

function clipPlaybackRate(
  locomotion: Locomotion,
  timing: PetTiming,
  scale: number,
  vx: number,
): number {
  const moving = locomotion === 'walk' || locomotion === 'run'
  const baseSpeed = gaitSpeed(locomotion, timing, scale)
  return moving && baseSpeed > 0 ? Math.abs(vx) / baseSpeed : 1
}

function chooseClipPause(clip: ClipTiming, rng: () => number): number {
  if (clip.mode !== 'loop') return 0
  return typeof clip.pause === 'number'
    ? clip.pause
    : clip.pause[0] + rng() * (clip.pause[1] - clip.pause[0])
}

interface ClipClock {
  readonly elapsed: number
  readonly pause: number
  readonly cycle: number
  readonly completeAfterHold: boolean
}

function resetClipClock(
  locomotion: Locomotion,
  activity: Activity,
  timing: PetTiming,
  rng: () => number,
): ClipClock {
  const clip = timingFor(timing, locomotion, activity)
  return {
    elapsed: 0,
    pause: chooseClipPause(clip, rng),
    cycle: 0,
    completeAfterHold: false,
  }
}

function advanceClipClock(
  pet: Pet,
  locomotion: Locomotion,
  activity: Activity,
  timing: PetTiming,
  scale: number,
  vx: number,
  dt: number,
  hold: number,
  rng: () => number,
): ClipClock {
  const clip = timingFor(timing, locomotion, activity)
  const rate = clipPlaybackRate(locomotion, timing, scale, vx)
  if (locomotion === 'fall' || dt <= 0 || rate <= 0) {
    return {
      elapsed: pet.clip.elapsed,
      pause: pet.clip.pause,
      cycle: pet.clip.cycle,
      completeAfterHold: clip.mode !== 'loop' && pet.clip.elapsed >= clip.duration,
    }
  }
  const advance = dt * rate
  if (clip.mode !== 'loop') {
    const elapsed = Math.min(clip.duration, pet.clip.elapsed + advance)
    return {
      elapsed,
      pause: 0,
      cycle: elapsed >= clip.duration ? 1 : 0,
      completeAfterHold: elapsed >= clip.duration && hold <= dt,
    }
  }

  let elapsed = Math.min(pet.clip.elapsed, clip.duration + pet.clip.pause)
  let pause = pet.clip.pause
  let cycle = pet.clip.cycle
  let remaining = advance
  let consumed = 0
  let completeAfterHold = false
  while (remaining > 0) {
    const cycleLength = clip.duration + pause
    const toBoundary = elapsed <= 0 ? cycleLength : cycleLength - elapsed
    if (toBoundary > remaining) {
      elapsed += remaining
      break
    }
    consumed += toBoundary
    remaining -= toBoundary
    elapsed = 0
    cycle++
    pause = chooseClipPause(clip, rng)
    if (consumed / rate + Number.EPSILON >= Math.max(0, hold)) completeAfterHold = true
  }
  return {
    elapsed,
    pause,
    cycle,
    completeAfterHold,
  }
}

// These short transitions are state, not elapsed wall time: callers advance
// their remaining durations with dt, while the painter derives expression
// progress from the same values.
const ANTICIPATE_DURATION = 0.15
const TAKEOFF_DURATION = 0.085
const TURN_DURATION = 0.11
const LAND_MIN_DURATION = 0.15
const LAND_MAX_DURATION = 0.22

function advancePausedPhase(pet: Pet, dt: number): Pet {
  const phaseHold = Math.max(0, pet.phaseHold - dt)
  let phaseTurned = pet.phaseTurned
  let dir = pet.dir
  if (pet.phase === 'turn' && !phaseTurned && phaseHold <= pet.phaseDuration / 2) {
    dir = -dir as 1 | -1
    phaseTurned = true
  }
  if (phaseHold === 0 && pet.phase === 'getup') {
    // Ending get-up hands control back to the ordinary behaviour chooser;
    // the next behaviour change resets the clip clock in one place.
    return {
      ...pet,
      dir,
      phase: 'none',
      phaseHold: 0,
      phaseDuration: 0,
      phaseTurned: false,
      activity: 'none',
      hold: 0,
      reacting: false,
    }
  }
  if (phaseHold === 0) {
    if (pet.phase === 'anticipate') {
      return {
        ...pet,
        dir,
        phase: 'takeoff',
        phaseHold: TAKEOFF_DURATION,
        phaseDuration: TAKEOFF_DURATION,
        phaseTurned: false,
        ledgeId: null,
        locomotion: 'fall',
      }
    }
    return { ...pet, dir, phase: 'none', phaseHold: 0, phaseDuration: 0, phaseTurned: false }
  }
  return { ...pet, dir, phaseHold, phaseTurned }
}

function landDuration(impactSpeed: number, maxFall: number): number {
  const impact = Math.min(1, Math.max(0, impactSpeed / Math.max(1, maxFall)))
  return LAND_MIN_DURATION + (LAND_MAX_DURATION - LAND_MIN_DURATION) * impact
}

/**
 * A command finished. The pet stops what it was doing and reacts.
 *
 * A falling pet is NOT interrupted: it has no say in the matter, and a cat
 * that grooms itself mid-air is the kind of detail that reads as a bug. The
 * answer is not dropped, though — it is owed, and given on landing.
 */
export function react(
  pet: Pet,
  outcome: Outcome,
  author: Author,
  timing: PetTiming,
  tuning: PetTuning = DEFAULT_TUNING,
): Pet {
  const mood = MOOD_OF[outcome]
  const activity = REACTION_OF[author][outcome]
  // Whatever it was watching is over, whether or not it may react.
  const done = { ...pet, attending: null, attendingFor: 0, vigilStage: 0 }
  if (pet.locomotion === 'fall') {
    return { ...done, mood, moodHold: tuning.moodHold, owed: activity }
  }
  return { ...give(done, activity, timing, tuning), mood, moodHold: tuning.moodHold }
}

/** Give the answer: the one place a reaction becomes the current behaviour.
 *
 * Shared by `react` and by the debt an airborne pet pays on landing, so the
 * two cannot drift into answering the same verdict differently. */
function give(pet: Pet, activity: Activity, timing: PetTiming, tuning: PetTuning): Pet {
  return {
    ...pet,
    locomotion: 'idle',
    activity,
    // Once reactions finish when their drawing finishes; loop and transition
    // reactions keep the caller's reaction cadence instead.
    hold: chosenHold(
      { locomotion: 'idle', activity, hold: tuning.reactionHold },
      timing,
      'reaction',
    ),
    reacting: true,
    answered: activity,
    owed: null,
    // This event has already replaced the activity before `step` runs, so
    // `step` cannot infer the external restart from locomotion/activity.
    clip: EMPTY_CLIP,
    boredom: 0,
  }
}

/**
 * A command STARTED. The animal settles down to watch it.
 *
 * Separate from `react` because it is not a verdict: nothing has happened
 * yet. Until now the pet learned only about endings, so during the minute a
 * build takes — the minute you are actually looking at the terminal — it
 * wandered about as though nothing were going on.
 */
export function attend(
  pet: Pet,
  author: Author,
  timing: PetTiming,
  tuning: PetTuning = DEFAULT_TUNING,
): Pet {
  if (pet.locomotion === 'fall') {
    return { ...pet, attending: author, attendingFor: 0, vigilStage: 0 }
  }
  // A reaction still playing is left to finish. The previous command's
  // verdict routinely lands AFTER the next command has started — the freeze
  // waits on a render fence and a start does not — so cutting it off here
  // would mean the answer to what you just ran is swallowed by the thing you
  // ran next. The attending menu takes over at the next choice either way.
  if (pet.reacting && pet.hold > 0) {
    return { ...pet, attending: author, attendingFor: 0, vigilStage: 0, boredom: 0 }
  }
  const activity = author === 'agent' ? 'sit' : 'lie'
  return {
    ...pet,
    attending: author,
    attendingFor: 0,
    vigilStage: 0,
    locomotion: 'idle',
    // reactionHold is an attention cadence, not a clip length.
    // Occupations keep this caller-selected hold and end at a cycle boundary.
    activity,
    hold: chosenHold({ locomotion: 'idle', activity, hold: tuning.reactionHold }, timing),
    reacting: false,
    boredom: 0,
  }
}

// ── Choosing what to do next ───────────────────────────────────────────────

interface Choice {
  readonly locomotion: Locomotion
  readonly activity: Activity
  readonly hold: number
  readonly weight: number
  /** Jump to the ledge above, when there is one within reach. */
  readonly ascend?: boolean
  /** Leave this ledge where it stands and drop to whatever is under it.
   *
   *  Stepping off the END is not enough on its own: a command block is the
   *  full width of the pane, and at a walking pace an animal needs the better
   *  part of a minute to reach an edge. Without a way to leave from the
   *  middle it stays on the ledge it landed on for as long as anyone watches,
   *  which is exactly the "decoration stuck to the screen" this feature is
   *  trying not to be. Descending is deliberately outside the noticeable
   *  budget: it is a quiet escape down, unlike the expressive jump upward,
   *  and excluding it keeps a full budget from trapping the animal on one
   *  ledge.
   */
  readonly descend?: boolean
}
// These are behaviour decisions, not drawing lengths: a cat washes for a
// sustained session and rests for much longer than either sheet takes to play.
// The sheet frame count remains in PetTiming; the menu holds are what the
// owner can retune to make the animal feel occupied rather than twitchy.
const GROOM_HOLD = 15
const LIE_HOLD = 60
const SIT_HOLD = 20
const STRETCH_HOLD = 1.5

/** The menu, per mood. A pleased cat shows off; a worried one fidgets and
 *  keeps still; a tired one has already stopped caring.
 *
 *  Order matters to the tests and so it is stated: the moving choices come
 *  first and the still ones last, so "pin the rng high" means "keep still"
 *  in every mood rather than whichever entry happens to be at the bottom. */
/** The one choice that is offered only when the terrain allows it. Weighted
 *  above descending, because a pet that sinks faster than it climbs ends on
 *  the floor whatever the numbers say. */
const ASCEND: Choice = {
  locomotion: 'walk',
  activity: 'none',
  hold: 1,
  weight: 26,
  ascend: true,
}

function menu(mood: Mood, attending: Author | null): readonly Choice[] {
  // Watching narrows the menu rather than replacing the mood. It keeps the
  // animal in place and near the work: no descending to another block, no
  // running off, no falling asleep on the job. It is still the same creature
  // — a worried cat watching a build still fidgets — which is why this is a
  // filter over the mood's menu and not a fifth menu of its own.
  if (attending !== null) {
    return attending === 'agent'
      ? [
          { locomotion: 'idle', activity: 'sit', hold: SIT_HOLD, weight: 50 },
          { locomotion: 'idle', activity: 'groom', hold: GROOM_HOLD, weight: 18 },
          { locomotion: 'walk', activity: 'none', hold: 1.6, weight: 18 },
          { locomotion: 'idle', activity: 'lie', hold: LIE_HOLD, weight: 14 },
        ]
      : [
          { locomotion: 'idle', activity: 'lie', hold: LIE_HOLD, weight: 46 },
          { locomotion: 'idle', activity: 'sit', hold: SIT_HOLD, weight: 22 },
          { locomotion: 'idle', activity: 'groom', hold: GROOM_HOLD, weight: 18 },
          { locomotion: 'walk', activity: 'none', hold: 1.6, weight: 14 },
        ]
  }
  return moodMenu(mood)
}

function moodMenu(mood: Mood): readonly Choice[] {
  const walk = (w: number): Choice => ({
    locomotion: 'walk',
    activity: 'none',
    hold: 4,
    weight: w,
  })
  switch (mood) {
    case 'pleased':
      return [
        walk(34),
        { locomotion: 'walk', activity: 'none', hold: 1, weight: 14, descend: true },
        { locomotion: 'run', activity: 'none', hold: 2, weight: 14 },
        { locomotion: 'idle', activity: 'stretch', hold: STRETCH_HOLD, weight: 20 },
        { locomotion: 'idle', activity: 'groom', hold: GROOM_HOLD, weight: 16 },
        { locomotion: 'idle', activity: 'sit', hold: SIT_HOLD, weight: 16 },
      ]
    case 'worried':
      return [
        walk(18),
        { locomotion: 'walk', activity: 'none', hold: 1, weight: 6, descend: true },
        { locomotion: 'idle', activity: 'sit', hold: SIT_HOLD, weight: 34 },
        { locomotion: 'idle', activity: 'scratch', hold: 2, weight: 22 },
        { locomotion: 'idle', activity: 'lie', hold: LIE_HOLD, weight: 26 },
      ]
    case 'tired':
      return [
        walk(8),
        { locomotion: 'walk', activity: 'none', hold: 1, weight: 4, descend: true },
        { locomotion: 'idle', activity: 'lie', hold: LIE_HOLD, weight: 40 },
        { locomotion: 'idle', activity: 'sit', hold: SIT_HOLD, weight: 30 },
        { locomotion: 'idle', activity: 'groom', hold: GROOM_HOLD, weight: 22 },
      ]
    default:
      return [
        walk(30),
        { locomotion: 'walk', activity: 'none', hold: 1, weight: 12, descend: true },
        { locomotion: 'idle', activity: 'sit', hold: SIT_HOLD, weight: 24 },
        { locomotion: 'idle', activity: 'groom', hold: GROOM_HOLD, weight: 20 },
        { locomotion: 'idle', activity: 'lie', hold: LIE_HOLD, weight: 14 },
        { locomotion: 'idle', activity: 'stretch', hold: STRETCH_HOLD, weight: 12 },
      ]
  }
}

function pick(choices: readonly Choice[], r: number): Choice {
  const total = choices.reduce((s, c) => s + c.weight, 0)
  let acc = 0
  const target = r * total
  for (const c of choices) {
    acc += c.weight
    if (target < acc) return c
  }
  return choices[choices.length - 1]
}

const NOTICEABLE_WINDOW = 60
const NOTICEABLE_LIMIT = 2
const REPETITION_EXEMPT: Record<string, true> = { sit: true, lie: true, sleep: true }

function choiceKey(choice: Choice): string {
  if (choice.ascend === true) return 'jump'
  if (choice.descend === true) return 'descend'
  return choice.locomotion === 'idle' ? choice.activity : choice.locomotion
}

function isNoticeableChoice(choice: Choice): boolean {
  return choice.ascend === true || choice.locomotion === 'run'
}

function weightedChoices(
  choices: readonly Choice[],
  recent: readonly string[],
  attending: Author | null,
  canNotice: boolean,
): readonly Choice[] {
  if (attending !== null) return choices
  return choices.map((choice) => {
    const key = choiceKey(choice)
    const recentAt = recent.indexOf(key)
    const repetitionScale =
      REPETITION_EXEMPT[key] === true ? 1 : recentAt === 0 ? 0 : recentAt === 1 ? 0.25 : 1
    // The budget never forces a more visible outcome than the walk it limits:
    // it reduces future walks while leaving an already-reached edge to turn.
    const edgeScale =
      choice.locomotion === 'walk' &&
      choice.ascend !== true &&
      choice.descend !== true &&
      !canNotice
        ? 0.25
        : 1
    const noticeScale = isNoticeableChoice(choice) && !canNotice ? 0 : 1
    return { ...choice, weight: choice.weight * repetitionScale * noticeScale * edgeScale }
  })
}

function rememberChoice(pet: Pet, choice: Choice): readonly string[] {
  if (pet.attending !== null) return pet.recentBehaviors
  return [choiceKey(choice), ...pet.recentBehaviors].slice(0, 2)
}

// ── The step ───────────────────────────────────────────────────────────────

/** The bottom of the pane is ground too, and the pet must be able to STAND
 *  there — otherwise a terminal with no frozen blocks has nowhere to put it.
 *  It is modelled as a ledge with a reserved id rather than as a special
 *  case, so every rule below has exactly one kind of ground to reason about.
 *  Block ledges are minted as `blk:<n>`, so the name cannot collide. */
export const FLOOR_ID = 'floor'

export interface StepEnv {
  readonly terrain: readonly Ledge[]
  /** The pane's own bottom edge, as ground. */
  readonly floor: Ledge
  readonly petHeight: number
  /** Source-to-display scale, computed once by the painter from the trim. */
  readonly petScale: number
  /** Clip modes and durations, supplied as data so this module stays pure. */
  readonly timing: PetTiming
  /** How wide the animal is drawn. The flee test is against its BOX plus a
   *  margin, not against a radius round its position: at 96px tall the cat is
   *  180px wide, so a cursor visibly on top of it is ninety pixels from the
   *  point a radius would measure — and it would sit there unbothered. */
  readonly petWidth?: number
  /** Active insertion point in host coordinates, only during a burst of typing. */
  readonly typing?: { readonly x: number; readonly top: number; readonly bottom: number } | null
  /** Where the pointer is, plus DOM facts measured by the overlay. */
  readonly pointer?: {
    readonly x: number
    readonly y: number
    readonly buttons?: number
    readonly selecting?: boolean
  } | null
}

/** Ground by identity, floor included. */
function groundOf(env: StepEnv, id: string | null): Ledge | null {
  const ground = id === FLOOR_ID ? env.floor : ledgeById(env.terrain, id)
  if (ground === null) return null
  return isLedgeUsable(ground, env.petHeight, env.floor.y) ? ground : null
}

const POINTER_FAST_SPEED = 240
const POINTER_FAST_APPROACH = 180
// Speed below this means the pointer is stationary for the sit timer.
const POINTER_STILL_SPEED = 12
const POINTER_STILL_DELAY = 0.65
const POINTER_CALM_LIMIT = 3
const POINTER_PETTING_SPEED = 96
const POINTER_PETTING_WINDOW = 1
const POINTER_PETTING_MIN_TURNS = 2
const PETTING_WINDOW_MIN = 15
const PETTING_WINDOW_MAX = 30
const PETTING_ACTIVITIES: readonly Activity[] = ['lie', 'stretch', 'groom']

function pettingReady(
  pointer: NonNullable<StepEnv['pointer']>,
  assessment: PointerAssessment,
  pettingAges: readonly number[],
): boolean {
  return (
    (pointer.buttons ?? 0) === 0 &&
    pointer.selecting !== true &&
    assessment.onBody &&
    assessment.speed <= POINTER_PETTING_SPEED &&
    assessment.turnAges.length >= POINTER_PETTING_MIN_TURNS &&
    !assessment.alarmed &&
    pettingAges.length === 0
  )
}
const POINTER_CALM_DURATION = 8
const POINTER_CALM_THRESHOLD_STEP = 0.35
// A slow approach is still movement, so it has its own wider threshold.
const POINTER_SLOW_APPROACH = 24

function pointerIsAlarming(speed: number, approach: number, calm: number): boolean {
  const calmScale = calmThresholdScale(calm)
  return speed >= POINTER_FAST_SPEED * calmScale || approach >= POINTER_FAST_APPROACH * calmScale
}

interface PointerAssessment {
  readonly near: boolean
  readonly onBody: boolean
  readonly direction: 1 | -1
  readonly speed: number
  readonly approach: number
  readonly still: number
  readonly calm: number
  readonly calmHold: number
  readonly alarmed: boolean
  readonly sample: { readonly x: number; readonly y: number } | null
  readonly motion: -1 | 0 | 1
  readonly turnAges: readonly number[]
}

function pointerAssessment(
  pet: Pet,
  env: StepEnv,
  x: number,
  y: number,
  dt: number,
  tuning: PetTuning,
): PointerAssessment {
  const sample = env.pointer ?? null
  const previous = pet.pointer
  const speed =
    sample !== null && previous !== null && dt > 0
      ? Math.hypot(sample.x - previous.x, sample.y - previous.y) / dt
      : 0
  const gestureEligible =
    sample !== null && (sample.buttons ?? 0) === 0 && sample.selecting !== true
  const deltaX = gestureEligible && previous !== null ? sample.x - previous.x : 0
  const motion: -1 | 0 | 1 = deltaX > 0 ? 1 : deltaX < 0 ? -1 : 0
  const turnAges = gestureEligible
    ? pet.pointerTurnAges.map((age) => age + dt).filter((age) => age < POINTER_PETTING_WINDOW)
    : []
  if (motion !== 0 && pet.pointerMotion !== 0 && motion !== pet.pointerMotion) turnAges.push(0)
  const lastMotion = gestureEligible ? (motion === 0 ? pet.pointerMotion : motion) : 0
  const centreY = y - env.petHeight / 2
  const halfW = (env.petWidth ?? env.petHeight) / 2
  const dx = sample === null ? 0 : x - sample.x
  const dy = sample === null ? 0 : centreY - sample.y
  const distance = Math.hypot(dx, dy)
  // The animal's BOX plus a margin, not a radius round its position. Two
  // reasons, both learned by watching a cat ignore a cursor sitting on it:
  // `y` is where it STANDS, so its body is the `petHeight` above that; and a
  // 96px cat is 180px wide, so its own edges are further from its centre than
  // any sensible radius.
  const near =
    sample !== null &&
    Math.abs(dx) <= halfW + tuning.fleeRadius &&
    Math.abs(dy) <= env.petHeight / 2 + tuning.fleeRadius
  const onBody = near && Math.abs(dx) <= halfW && Math.abs(dy) <= env.petHeight / 2
  const direction = dx >= 0 ? 1 : -1
  const approach =
    sample !== null && previous !== null && distance > 0 && dt > 0
      ? ((sample.x - previous.x) * dx + (sample.y - previous.y) * dy) / distance / dt
      : 0
  const still = near && speed <= POINTER_STILL_SPEED ? pet.pointerStill + dt : 0
  let calm = pet.pointerCalm
  let calmHold = Math.max(0, pet.pointerCalmHold - (near ? 0 : dt))
  const alarming = near && pointerIsAlarming(speed, approach, calm)
  let alarmed = pet.pointerAlarmed
  if (near && !pet.pointerNear) alarmed = alarming
  else if (alarming) alarmed = true
  if (!near && pet.pointerNear && !pet.pointerAlarmed) {
    calm = Math.min(POINTER_CALM_LIMIT, calm + 1)
    calmHold = POINTER_CALM_DURATION
  }
  if (!near && calmHold === 0) calm = 0
  return {
    near,
    onBody,
    direction,
    speed,
    approach,
    still,
    calm,
    calmHold,
    alarmed,
    sample: sample === null ? null : { x: sample.x, y: sample.y },
    motion: lastMotion,
    turnAges,
  }
}

function calmThresholdScale(calm: number): number {
  return 1 + calm * POINTER_CALM_THRESHOLD_STEP
}

const VIGIL_SETTLE_AT = 5
const VIGIL_QUIET_AT = 20
const VIGIL_CHANGE_AT = 60

const HUMAN_AWAY_AFTER = 5 * 60
const HUMAN_RETURN_HOLD = 1

/** Record one raw human activity event and wake the pet once per absence. */
export function humanActivity(pet: Pet, timing: PetTiming): Pet {
  if (!pet.humanAway || pet.locomotion === 'fall') return { ...pet, humanIdle: 0 }
  const activity: Activity = 'stretch'
  return {
    ...pet,
    humanIdle: 0,
    humanAway: false,
    locomotion: 'idle',
    activity,
    hold: chosenHold({ locomotion: 'idle', activity, hold: HUMAN_RETURN_HOLD }, timing),
    phase: 'none',
    phaseHold: 0,
    phaseDuration: 0,
    phaseTurned: false,
    reacting: false,
    boredom: 0,
  }
}

/**
 * Advance the pet by `dt` seconds. `rng` returns [0,1).
 *
 * The order matters: ground is resolved BEFORE anything is decided, because
 * a pet whose ledge just vanished has no business choosing to groom itself.
 */
export function step(
  pet: Pet,
  env: StepEnv,
  dt: number,
  rng: () => number,
  tuning: PetTuning = DEFAULT_TUNING,
): Pet {
  let next: Pet = {
    ...pet,
    humanIdle: Math.min(HUMAN_AWAY_AFTER, pet.humanIdle + dt),
    humanAway: pet.humanAway || pet.humanIdle + dt >= HUMAN_AWAY_AFTER,
    noticeableAges: pet.noticeableAges
      .map((age) => age + dt)
      .filter((age) => age < NOTICEABLE_WINDOW),
    pettingAges: pet.pettingAges.map((age) => age + dt).filter((age) => age < pet.pettingWindow),
  }

  // 1. Resolve the world before phases. A block can move or disappear while
  //    a visual transition is paused; the pet must ride it or fall at once.
  const standing = groundOf(env, next.ledgeId)
  if (next.locomotion !== 'fall' && standing === null) {
    next = {
      ...next,
      locomotion: 'fall',
      ledgeId: null,
      vy: 0,
      vx: 0,
      activity: 'none',
      hold: 0,
      phase: 'none',
      phaseHold: 0,
      phaseDuration: 0,
      phaseTurned: false,
    }
  }

  // Pointer history is advanced before every early return, including a fall
  // and a paused motion phase. The overlay only supplies positions; keeping
  // the measurement here means each encounter remains part of the pure state.
  const pointer = pointerAssessment(next, env, next.x, next.y, dt, tuning)
  next = {
    ...next,
    pointer: pointer.sample,
    pointerSpeed: pointer.speed,
    pointerApproach: pointer.approach,
    pointerStill: pointer.still,
    pointerNear: pointer.near,
    pointerAlarmed: pointer.alarmed,
    pointerCornered: pointer.alarmed ? next.pointerCornered : false,
    pointerCalm: pointer.calm,
    pointerCalmHold: pointer.calmHold,
    pointerMotion: pointer.motion,
    pointerTurnAges: pointer.turnAges,
  }
  if (next.attending !== null) next = { ...next, attendingFor: next.attendingFor + dt }

  if (next.phase === 'takeoff') {
    const phaseHold = next.phaseHold - dt
    next =
      phaseHold > 0
        ? { ...next, phaseHold }
        : { ...next, phase: 'none', phaseHold: 0, phaseDuration: 0, phaseTurned: false }
    return fall(next, env, dt, tuning)
  }
  if (next.locomotion === 'fall') return fall(next, env, dt, tuning)

  const ledge = standing as Ledge
  // A ledge that moved (the view scrolled) carries the pet with it.
  const y = ledge.y
  let x = Math.min(Math.max(next.x, ledge.x0), ledge.x1)
  // A motion phase intentionally completes without checking the pointer or
  // choosing a new behaviour; its world position still follows the ledge.
  if (
    next.phase === 'anticipate' ||
    next.phase === 'land' ||
    next.phase === 'turn' ||
    next.phase === 'getup'
  ) {
    const phased = advancePausedPhase({ ...next, x, y, vx: 0 }, dt)
    if (phased.locomotion === 'fall') return fall(phased, env, dt, tuning)
    if (phased.phase !== 'none') return phased
    next = phased
  }
  // An answer owed from mid-air is given the moment the feet are down and the
  // landing has played out. Paid here rather than inside `fall` so the debt
  // survives a landing that runs straight into a turn or a get-up: the pet is
  // grounded and out of every transition exactly once, and this is that point.
  if (next.owed !== null) next = give(next, next.owed, env.timing, tuning)
  let dir = next.dir
  let vx = next.vx
  let hold: number = next.hold
  let activity: Activity = next.activity
  let locomotion: Locomotion = next.locomotion
  let boredom: number = next.boredom
  let reacting: boolean = next.reacting

  // 2. Mood decays. It is a colour on the behaviour, not a state to be stuck in.
  let { mood, moodHold } = next
  moodHold = Math.max(0, moodHold - dt)
  if (moodHold === 0 && mood !== 'tired') mood = 'calm'

  // 3. The pointer. `pointer.alarmed` is the one threat decision; this step
  // only chooses the response to it.
  const threat = pointer.near ? pointer.direction : 0
  const onBody = pointer.onBody && pointer.still > 0
  let petting = false
  const caret = env.typing
  const clearance = (env.petWidth ?? env.petHeight) / 2 + 12
  const nearTyping =
    caret != null &&
    caret.bottom >= y - env.petHeight - 4 &&
    caret.top <= y + 4 &&
    Math.abs(x - caret.x) <= clearance
  if (nearTyping) {
    // Prefer the short way out, unless the end of the ledge would leave the
    // body over the text. At a wall, run past the caret into the open space.
    const left = caret.x - ledge.x0
    const right = ledge.x1 - caret.x
    dir = x < caret.x ? -1 : 1
    if ((dir < 0 ? left : right) <= clearance) dir = right >= left ? 1 : -1
    locomotion = 'run'
    activity = 'none'
    reacting = false
    hold = 0.35
    boredom = 0
  } else if (env.pointer != null && pettingReady(env.pointer, pointer, next.pettingAges)) {
    const pettingActivity =
      PETTING_ACTIVITIES[
        Math.min(PETTING_ACTIVITIES.length - 1, Math.floor(rng() * PETTING_ACTIVITIES.length))
      ]
    locomotion = 'idle'
    activity = pettingActivity
    reacting = false
    hold = chosenHold(
      { locomotion: 'idle', activity: pettingActivity, hold: tuning.reactionHold },
      env.timing,
    )
    vx = 0
    boredom = 0
    petting = true
    next = {
      ...next,
      pettingAges: [0],
      pettingWindow: PETTING_WINDOW_MIN + rng() * (PETTING_WINDOW_MAX - PETTING_WINDOW_MIN),
    }
  } else {
    const slowApproach =
      pointer.near && pointer.approach > POINTER_SLOW_APPROACH && !pointer.alarmed
    if (threat !== 0 && !(next.reacting && next.hold > 0)) {
      if (pointer.alarmed && next.pointerCornered) {
        locomotion = 'idle'
        activity = 'sit'
        reacting = false
        hold = Math.max(hold, POINTER_STILL_DELAY)
        dir = -threat as 1 | -1
        vx = 0
        boredom = 0
      } else if (pointer.alarmed) {
        locomotion = 'run'
        activity = 'none'
        reacting = false
        hold = Math.max(hold, 0.5)
        dir = threat
        boredom = 0
      } else if (onBody) {
        locomotion = 'walk'
        activity = 'none'
        reacting = false
        hold = Math.max(hold, 0.5)
        dir = threat
        boredom = 0
      } else if (pointer.still >= POINTER_STILL_DELAY || slowApproach) {
        locomotion = 'idle'
        activity = 'sit'
        reacting = false
        hold = Math.max(hold, POINTER_STILL_DELAY)
        dir = -threat as 1 | -1
        boredom = 0
      }
    }
  }

  // 4. Move with a signed velocity. The displayed scale and pack stride are
  //    the sole source of the gait target; braking is explicit so a reversal
  //    cannot snap the feet to the other side of the body.
  if (!petting && (locomotion === 'walk' || locomotion === 'run')) {
    const target = dir * gaitSpeed(locomotion, env.timing, env.petScale)
    vx = approach(vx, target, dt, tuning.gaitRamp)
    x += vx * dt
    const past = vx < 0 && x <= ledge.x0 ? -1 : vx > 0 && x >= ledge.x1 ? 1 : 0
    if (past !== 0) {
      // The budget never forces a more visible outcome than the walk it
      // limits: once the edge is reached, turning is unavoidable. A turn
      // reached with a full window is therefore not charged as discretionary.
      const chargeTurn = next.attending === null && next.noticeableAges.length < NOTICEABLE_LIMIT
      const corneredByPointer = !nearTyping && pointer.alarmed && threat === past
      x = past > 0 ? ledge.x1 : ledge.x0
      if (corneredByPointer) {
        // A threat at the edge has nowhere to flee. Stop at the boundary and
        // face the pointer instead of repeatedly falling and landing in place.
        return {
          ...next,
          x,
          y,
          dir: -threat as 1 | -1,
          vx: 0,
          ledgeId: ledge.id,
          locomotion: 'idle',
          activity: 'sit',
          hold: Math.max(hold, POINTER_STILL_DELAY),
          reacting: false,
          pointerCornered: true,
          clip: next.pointerCornered ? next.clip : EMPTY_CLIP,
          mood,
          moodHold,
          boredom: 0,
        }
      }
      const voluntaryStepOff = rng() < tuning.stepOff
      if (next.attending === null && ledge.id !== FLOOR_ID && voluntaryStepOff) {
        // Off the end, and whatever is below catches it. The landing is the
        // ordinary swept one, so the animal may drop past several ledges or
        // all the way to the floor — which is the point: this is how it gets
        // from the chip it was on to the block two commands down.
        //
        // It leaves AT the edge, not one pixel past it. Command blocks are
        // all the same width, so a step that overshot by a pixel would miss
        // every one of them and land on the floor every single time — the
        // animal would live on the floor and visit the blocks only on the way
        // down.
        return {
          ...next,
          x,
          y,
          dir: past > 0 ? 1 : -1,
          vx: 0,
          ledgeId: null,
          locomotion: 'fall',
          activity: 'none',
          hold: 0,
          vy: 0,
          mood,
          moodHold,
          boredom: 0,
        }
      }
      vx = 0
      return {
        ...next,
        noticeableAges: chargeTurn ? [...next.noticeableAges, 0] : next.noticeableAges,
        x,
        y,
        dir,
        vx,
        locomotion,
        activity,
        hold,
        mood,
        moodHold,
        boredom,
        phase: 'turn',
        phaseHold: TURN_DURATION,
        phaseDuration: TURN_DURATION,
        phaseTurned: false,
        ledgeId: ledge.id,
      }
    }
    boredom = 0
  } else if (!petting) {
    vx = approach(
      vx,
      0,
      dt,
      tuning.gaitRamp,
      Math.max(
        gaitSpeed('walk', env.timing, env.petScale),
        gaitSpeed('run', env.timing, env.petScale),
      ),
    )

    boredom += dt
  }
  // Watching has its own clock, independent of output and of the ordinary
  // occupation hold. Milestones are one-shot; stage 3 is deliberately
  // terminal, so a long command never loops a two-minute routine forever.
  if (next.attending !== null && locomotion !== 'run') {
    let stage = next.vigilStage
    let vigilActivity: Activity | null = null
    if (stage < 1 && next.attendingFor >= VIGIL_SETTLE_AT) {
      stage = 1
      vigilActivity = next.attending === 'shell' ? 'sit' : 'lie'
    } else if (stage < 2 && next.attendingFor >= VIGIL_QUIET_AT) {
      stage = 2
      vigilActivity = next.attending === 'shell' ? 'lie' : 'sit'
    } else if (stage < 3 && next.attendingFor >= VIGIL_CHANGE_AT) {
      stage = 3
      vigilActivity = next.attending === 'shell' ? 'stretch' : 'groom'
    }
    if (vigilActivity !== null) {
      locomotion = 'idle'
      activity = vigilActivity
      hold = chosenHold(
        { locomotion: 'idle', activity: vigilActivity, hold: tuning.reactionHold },
        env.timing,
      )
      reacting = false
      next = { ...next, vigilStage: stage }
    } else if (stage !== next.vigilStage) {
      next = { ...next, vigilStage: stage }
    }
  }

  // 5. Long enough with nothing to do and the cat goes to sleep. This is the
  //    one activity that is not chosen from the menu — it is arrived at.
  // Watching keeps it awake: a pet that dozed off during your build would be
  // reporting the opposite of what is happening.
  let sleepStarted = false
  if (next.attending === null && boredom >= tuning.sleepAfter && activity !== 'sleep') {
    mood = 'tired'
    moodHold = 0
    locomotion = 'idle'
    activity = 'sleep'
    hold = 0
    reacting = false
    sleepStarted = true
  }
  if (activity === 'sleep' && !sleepStarted) {
    return { ...next, x, y, dir, vx, mood: 'tired', moodHold: 0, boredom, ledgeId: ledge.id }
  }
  const behaviorChanged = locomotion !== next.locomotion || activity !== next.activity
  let clipNeedsReset = behaviorChanged
  let clock: ClipClock = { elapsed: 0, pause: 0, cycle: 0, completeAfterHold: false }
  if (!behaviorChanged) {
    clock = advanceClipClock(
      next,
      locomotion,
      activity,
      env.timing,
      env.petScale,
      vx,
      dt,
      hold,
      rng,
    )
  }
  // An occupation exists from the frame its choice starts until its requested
  // hold has elapsed and the drawing cycle in progress has closed. The pure
  // state owns this interval because it receives dt and timing directly; the
  // painter only reads `clip.elapsed` and never decides when behaviour ends.
  hold -= dt
  // A zero-hold, zero-elapsed state is the menu boundary used by a newly
  // standing pet. Any positive hold or completed cycle means the behaviour
  // already started and must be allowed to close before another is chosen.
  const behaviorAlreadyStarted = next.hold > 0 || next.clip.elapsed > 0 || next.clip.cycle > 0
  if (hold <= 0 && !clock.completeAfterHold && !clipNeedsReset && behaviorAlreadyStarted) {
    return {
      ...next,
      x,
      y,
      dir,
      vx,
      locomotion,
      activity,
      hold,
      reacting,
      clip: { elapsed: clock.elapsed, pause: clock.pause, cycle: clock.cycle },
      mood,
      moodHold,
      boredom,
      ledgeId: ledge.id,
    }
  }
  if (
    hold <= 0 &&
    clock.completeAfterHold &&
    timingFor(env.timing, locomotion, activity).mode === 'transition'
  ) {
    const phaseDuration = timingFor(env.timing, locomotion, activity).duration
    return {
      ...next,
      x,
      y,
      dir,
      vx: 0,
      locomotion: 'idle',
      activity,
      hold: 0,
      reacting: false,
      phase: 'getup',
      phaseHold: phaseDuration,
      phaseDuration,
      phaseTurned: false,
      clip: { elapsed: clock.elapsed, pause: clock.pause, cycle: clock.cycle },
      mood,
      moodHold,
      boredom,
      ledgeId: ledge.id,
    }
  }
  let quieting = false
  if (hold <= 0 && next.attending !== null && next.vigilStage >= 3 && locomotion === 'idle') {
    // After the final gesture, observation intentionally freezes in a quiet
    // pose until the command ends. A pointer alarm has already changed
    // locomotion to run above, so it is never swallowed by this guard.
    const quiet = next.attending === 'shell' ? 'lie' : 'sit'
    activity = quiet
    hold = 0
    reacting = false
    quieting = true
  }
  if (quieting) clipNeedsReset = true
  const up =
    next.attending === null && !next.humanAway
      ? ledgeAbove(env.terrain, x, y, tuning.jumpReach)
      : null
  if (!quieting && !sleepStarted && hold <= 0) {
    const offered =
      up === null ? menu(mood, next.attending) : [...menu(mood, next.attending), ASCEND]
    const choices = weightedChoices(
      offered,
      next.recentBehaviors,
      next.attending,
      next.noticeableAges.length < NOTICEABLE_LIMIT && !next.humanAway,
    )
    const c = pick(choices, rng())
    if (c.ascend === true && up !== null) {
      return {
        ...next,
        recentBehaviors: rememberChoice(next, c),
        noticeableAges: [...next.noticeableAges, 0],
        x,
        y,
        dir,
        vx: 0,
        ledgeId: ledge.id,
        locomotion: 'idle',
        activity: 'none',
        hold: 0,
        reacting: false,
        phase: 'anticipate',
        phaseHold: ANTICIPATE_DURATION,
        phaseDuration: ANTICIPATE_DURATION,
        phaseTurned: false,
        // Aimed at the shelf, with a little to spare so it clears the edge
        // and is caught on the way down rather than grazing it.
        vy: -Math.sqrt(2 * tuning.gravity * (y - up.y + JUMP_MARGIN)),
        mood,
        moodHold,
        boredom: 0,
      }
    }
    if (c.descend === true) {
      return {
        ...next,
        recentBehaviors: rememberChoice(next, c),
        x,
        y,
        dir,
        vx: 0,
        ledgeId: null,
        locomotion: 'fall',
        activity: 'none',
        hold: 0,
        vy: 0,
        mood,
        moodHold,
        boredom: 0,
      }
    }
    locomotion = c.locomotion
    activity = c.activity
    hold = chosenHold(c, env.timing)
    reacting = false
    next = { ...next, recentBehaviors: rememberChoice(next, c) }
    if (c.locomotion === 'run' && next.attending === null) {
      next = { ...next, noticeableAges: [...next.noticeableAges, 0] }
    }
    if (c.locomotion !== 'idle' && rng() < 0.5) dir = (dir * -1) as 1 | -1
    clipNeedsReset = true
  }

  if (clipNeedsReset) {
    clock = resetClipClock(locomotion, activity, env.timing, rng)
  }
  return {
    ...next,
    x,
    y,
    vx,
    dir,
    locomotion,
    activity,
    hold,
    reacting,
    mood,
    moodHold,
    boredom,
    ledgeId: ledge.id,
    clip: { elapsed: clock.elapsed, pause: clock.pause, cycle: clock.cycle },
  }
}

function landingPrediction(
  pet: Pet,
  env: StepEnv,
  tuning: PetTuning,
  vy = pet.vy,
): { readonly in: number; readonly target: string } | null {
  if (vy < 0) return null
  const ledge = ledgeCrossed(env.terrain, pet.x, pet.y, env.floor.y)
  const targetY = ledge?.y ?? env.floor.y
  if (targetY <= pet.y) return null
  const gravity = Math.max(0.1, tuning.gravity)
  const discriminant = vy * vy + 2 * gravity * (targetY - pet.y)
  return {
    in: (-vy + Math.sqrt(discriminant)) / gravity,
    target: ledge?.id ?? FLOOR_ID,
  }
}

/** Extra rise above the target, so the arc peaks over the shelf and the
 *  animal is caught coming down instead of grazing the edge. */
const JUMP_MARGIN = 16

function fall(pet: Pet, env: StepEnv, dt: number, tuning: PetTuning): Pet {
  // Negative vy is a jump on its way up. Nothing is caught while rising —
  // `ledgeCrossed` only considers a descending segment — so the animal sails
  // past the shelf it is aiming for and is caught by it coming back down,
  // which is also what makes the arc read as a jump rather than a lift.
  const vy = Math.min(tuning.maxFall, pet.vy + tuning.gravity * dt)
  const from = pet.y
  const to = from + vy * dt
  const prediction = landingPrediction(pet, env, tuning, vy)
  const landed = ledgeCrossed(env.terrain, pet.x, from, to)
  if (landed) {
    const phaseDuration = landDuration(Math.abs(vy), tuning.maxFall)
    return {
      ...pet,
      ledgeId: landed.id,
      x: Math.min(Math.max(pet.x, landed.x0), landed.x1),
      y: landed.y,
      vy: 0,
      locomotion: 'idle',
      activity: 'sit',
      hold: 1.2,
      phase: 'land',
      phaseHold: phaseDuration,
      phaseDuration,
      landingIn: null,
      landingTarget: null,
      phaseTurned: false,
      boredom: 0,
    }
  }
  if (to >= env.floor.y) {
    const phaseDuration = landDuration(Math.abs(vy), tuning.maxFall)
    return {
      ...pet,
      ledgeId: FLOOR_ID,
      x: Math.min(Math.max(pet.x, env.floor.x0), env.floor.x1),
      y: env.floor.y,
      vy: 0,
      locomotion: 'idle',
      activity: 'sit',
      hold: 1.2,
      phase: 'land',
      phaseHold: phaseDuration,
      phaseDuration,
      landingIn: null,
      landingTarget: null,
      phaseTurned: false,
      boredom: 0,
    }
  }
  return {
    ...pet,
    y: to,
    vy,
    landingIn: prediction?.in ?? null,
    landingTarget: prediction?.target ?? null,
  }
}

/** True while the pet is standing on the pane's own bottom edge rather than
 *  on a command block. */
export function onFloor(pet: Pet): boolean {
  return pet.ledgeId === FLOOR_ID
}
