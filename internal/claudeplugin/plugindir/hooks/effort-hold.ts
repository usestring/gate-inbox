import type { Register } from 'claude-code'

// Claude Code runs the rest of a turn at the effort a loaded skill's
// frontmatter names, even when that is below the level the session was
// started or /effort'd at. A board session runs at the level its operator
// picked, so this keeps each request of a turn at or above the level the turn
// began at. A skill asking for more still gets it, and /effort still moves the
// session: the floor is relearned from each turn's first request, which no
// skill loaded during that turn has lowered yet.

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

// Off when the launch says so (the tool block's hold_effort), and when
// CLAUDE_CODE_EFFORT_LEVEL names a level: Claude Code then sends that level on
// every request whatever a skill names and refuses /effort, so a level taken
// from /effort here would only lift requests above the lock.
async function isOff($: { env: { get: (name: string) => Promise<string | undefined> } }): Promise<boolean> {
  if ((await $.env.get('GATE_INBOX_EFFORT_HOLD')) === 'off') return true
  return levelOf(await $.env.get('CLAUDE_CODE_EFFORT_LEVEL')) !== undefined
}

export const register: Register = on => {
  let off: boolean | undefined
  // The main loop's own level: what its last turn began at, or what /effort
  // set since.
  let session: Level | undefined
  // The main loop's running turn, undefined between turns.
  let mainTurn: string | undefined
  // A skill expanded between turns was typed as the next prompt (/name), so it
  // sets that turn's level from its first request on.
  let typed = false
  // Each running turn's floor, the main loop's and every subagent's.
  const floors = new Map<string, Level | undefined>()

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
    return result
  })

  on('command.run', { command: 'model' }, async ($, e, next) => {
    const result = await next(e)
    // Another model can come with another effort.
    session = undefined
    return result
  })

  on('turn.step', async function* ($, e, next) {
    off ??= await isOff($)
    if (off) return yield* next(e)
    const asked = levelOf(e.effort)
    const isMain = e.agentId === undefined
    if (!floors.has(e.turnId)) {
      let floor = asked
      if (isMain) {
        if (typed || e.index > 0) floor = session ?? asked
        else session = asked
        typed = false
      }
      floors.set(e.turnId, floor)
    }
    if (isMain) mainTurn = e.turnId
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
