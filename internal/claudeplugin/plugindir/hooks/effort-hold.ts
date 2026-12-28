import type { Register } from 'claude-code'

// Claude Code runs the rest of a turn at the effort a loaded skill's
// frontmatter names, even when that is below the level the session was
// started or /effort'd at. A board session runs at the level its operator
// picked, so this keeps each request of a turn at or above the level the turn
// began at. A skill asking for more still gets it, and /effort still moves the
// session: the floor is relearned from each turn's first request, which no
// skill loaded during that turn has lowered yet.
//
// A level the session moves to is also reported to the board, which keeps it
// on the session's row so the next launch (a restart, a wake, a revive) comes
// back at it rather than at the one it was launched at. `/effort <level>`
// names it at once; the bare /effort picker and the /model picker's effort
// slider show it only in the next turn's first request, and `/effort auto`
// hands the level back to the board's default. A skill's level, a typed
// skill's turn and a subagent's run are never reported.

const LEVELS = ['low', 'medium', 'high', 'xhigh', 'max'] as const
type Level = (typeof LEVELS)[number]

// A level by name, or undefined for anything else: no effort at all, or a
// number, which only an internal build sends and which passes as it came.
function levelOf(value: unknown): Level | undefined {
  if (typeof value !== 'string') return undefined
  const name = value.trim().toLowerCase()
  return LEVELS.find(level => level === name)
}

function below(asked: Level, floor: Level): boolean {
  return LEVELS.indexOf(asked) < LEVELS.indexOf(floor)
}

// CLAUDE_CODE_EFFORT_LEVEL naming a level locks it: Claude Code then sends
// that level on every request whatever a skill names and refuses /effort, so
// the hold would only lift requests above the lock. Set at all (`auto` and
// `unset` too) it decides the level of every launch, so no level the session
// shows is its own pick to report. The hold is also off when the launch says
// so (the tool block's hold_effort); the report is not.
type Env = { held: boolean; reports: boolean; bin: string }

async function readEnv($: { env: { get: (name: string) => Promise<string | undefined> } }): Promise<Env> {
  const lock = await $.env.get('CLAUDE_CODE_EFFORT_LEVEL')
  const held = levelOf(lock) === undefined && (await $.env.get('GATE_INBOX_EFFORT_HOLD')) !== 'off'
  const bin = ((await $.env.get('GATE_INBOX_BIN')) ?? '').trim()
  return { held, reports: (lock ?? '').trim() === '' && bin !== '', bin }
}

type Runner = {
  process: { run: (argv: readonly string[], init?: { stdin?: string; timeoutMs?: number }) => Promise<unknown> }
}

// What the board is told: a level, "" for `/effort auto`, and whether it was
// only seen on a turn's first request rather than named.
type Picked = { effort: string; seen?: boolean }

// Runs a report once the one before it has, and resolves whatever it came
// to: reports run off every turn, so a failed or slow one never holds a
// request, and a later level never lands before an earlier one.
function report($: Runner, bin: string, after: Promise<unknown>, picked: Picked): Promise<unknown> {
  return after
    .then(() => $.process.run([bin, 'hook', 'effort-picked'], { stdin: JSON.stringify(picked), timeoutMs: 15000 }))
    .catch(() => undefined)
}

export const register: Register = on => {
  let env: Env | undefined
  // The main loop's own level: what its last turn began at, or what /effort
  // set since.
  let session: Level | undefined
  // The level the main loop's last untyped turn began at, and whether a
  // picker may have moved it since, which that turn's successor will show.
  let shown: Level | undefined
  let pending = false
  // The main loop's running turn, undefined between turns.
  let mainTurn: string | undefined
  // A skill expanded between turns was typed as the next prompt (/name), so it
  // sets that turn's level from its first request on.
  let typed = false
  // Each running turn's floor, the main loop's and every subagent's.
  const floors = new Map<string, Level | undefined>()
  // The last report sent, which the next one runs after.
  let reported: Promise<unknown> = Promise.resolve()

  on('skill.prompt', ($, e, next) => {
    if (mainTurn === undefined) typed = true
    return next(e)
  })

  on('command.run', { command: 'effort' }, async ($, e, next) => {
    const result = await next(e)
    // `/effort auto` and the picker leave the level unknown until the next
    // turn shows it; a named level also holds the rest of a running turn.
    session = levelOf(e.args)
    if (session !== undefined && mainTurn !== undefined) floors.set(mainTurn, session)
    env ??= await readEnv($)
    if (!env.reports) return result
    if (session !== undefined) {
      reported = report($, env.bin, reported, { effort: session })
      shown = session
      pending = false
    } else if (e.args.trim().toLowerCase() === 'auto') {
      reported = report($, env.bin, reported, { effort: '' })
      pending = false
    } else {
      pending = true
    }
    return result
  })

  on('command.run', { command: 'model' }, async ($, e, next) => {
    const result = await next(e)
    // Another model can come with another effort.
    session = undefined
    // The picker (a bare /model) carries an effort slider; a model named
    // outright moves no level of the session's own.
    if (e.args.trim() === '') pending = true
    return result
  })

  on('turn.step', async function* ($, e, next) {
    env ??= await readEnv($)
    const asked = levelOf(e.effort)
    const isMain = e.agentId === undefined
    if (!floors.has(e.turnId)) {
      let floor = asked
      if (isMain) {
        if (typed || e.index > 0) floor = session ?? asked
        else {
          session = asked
          if (pending && env.reports && asked !== undefined && asked !== shown) {
            reported = report($, env.bin, reported, { effort: asked, seen: true })
          }
          pending = false
          shown = asked
        }
        typed = false
      }
      floors.set(e.turnId, floor)
    }
    if (isMain) mainTurn = e.turnId
    if (!env.held) return yield* next(e)
    const floor = floors.get(e.turnId)
    if (floor !== undefined && asked !== undefined && below(asked, floor)) {
      return yield* next({ ...e, effort: floor })
    }
    return yield* next(e)
  })

  on('turn.complete', ($, e, next) => {
    floors.delete(e.turnId)
    if (e.agentId === undefined) mainTurn = undefined
    return next(e)
  })
}
