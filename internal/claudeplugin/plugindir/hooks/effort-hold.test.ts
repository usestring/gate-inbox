import { expect, mock, test } from 'claude-code/testing'
import type { Engine } from 'claude-code/testing'
import type { On } from 'claude-code'

type Effort = 'low' | 'medium' | 'high' | 'xhigh' | 'max' | number

// The engine beneath the plugins: each request records the effort that
// reached it, and the other events answer as core would.
function engine(on: On, env: Record<string, string> = {}): (Effort | undefined)[] {
  const sent: (Effort | undefined)[] = []
  mock.env(on, env)
  on('turn.step', async function* (_$, e) {
    sent.push(e.effort)
    return { turnId: e.turnId, index: e.index, answer: '', toolUses: [], stopReason: null, usage: null }
  })
  on('turn.complete', (_$, e) => ({ text: e.answer }))
  on('skill.prompt', (_$, e) => ({ text: e.text }))
  on('command.run', () => ({ text: '' }))
  return sent
}

const BIN = '/opt/gate-inbox/bin/gate-inbox'

// The board beneath the plugins: what each `gate-inbox hook effort-picked`
// was handed. fail makes every run reject, as a binary that cannot start does.
function board(on: On, fail = false): unknown[] {
  const reports: unknown[] = []
  on('process.run', (_$, e) => {
    if (fail) throw new Error('cannot start')
    expect(e.argv).toEqual([BIN, 'hook', 'effort-picked'])
    reports.push(JSON.parse(e.init?.stdin ?? 'null'))
    return { value: { exitCode: 0, stdout: '', stderr: '', isStdoutTruncated: false, isStderrTruncated: false } }
  })
  return reports
}

// Reports run off the turn; give them the moments they take to land.
async function settle(): Promise<void> {
  for (let i = 0; i < 100; i++) await Promise.resolve()
}

async function step($: Engine, turnId: string, index: number, effort?: Effort, agentId?: string): Promise<void> {
  const stream = $.turn.step({ turnId, index, model: 'claude-opus-5-5', effort, messageCount: index + 1, agentId })
  for await (const _ of stream) {
    // A request with no response streams nothing; read it to its end.
  }
  await stream.result
}

async function end($: Engine, turnId: string, agentId?: string): Promise<void> {
  await $.turn.complete({ turnId, agentId, answer: '', durationMs: 1, isAborted: false, reason: 'answer' })
}

async function skill($: Engine, effort: Effort): Promise<void> {
  await $.skill.prompt({ skill: 'tidy', text: 'Tidy up.', frontmatter: { effort }, source: 'userSettings' })
}

async function command($: Engine, name: string, args: string): Promise<void> {
  await $.command.run({
    command: name,
    args,
    origin: { kind: 'composer' },
    presentation: { isFullscreen: false, columns: 80 },
  })
}

test('a skill that asks for less is held at the level the turn began at', async ($, on) => {
  const sent = engine(on)
  await step($, 't1', 0, 'max')
  await skill($, 'low')
  await step($, 't1', 1, 'low')
  await step($, 't1', 2, 'low')
  expect(sent).toEqual(['max', 'max', 'max'])
})

test('a skill that asks for more still raises the turn', async ($, on) => {
  const sent = engine(on)
  await step($, 't1', 0, 'high')
  await skill($, 'max')
  await step($, 't1', 1, 'max')
  expect(sent).toEqual(['high', 'max'])
})

test('/effort moves the level later turns are held at', async ($, on) => {
  const sent = engine(on)
  await step($, 't1', 0, 'max')
  await end($, 't1')
  await command($, 'effort', 'high')
  await step($, 't2', 0, 'high')
  await skill($, 'low')
  await step($, 't2', 1, 'low')
  expect(sent).toEqual(['max', 'high', 'high'])
})

test('/effort during a turn holds the rest of it at the new level', async ($, on) => {
  const sent = engine(on)
  await step($, 't1', 0, 'max')
  await command($, 'effort', 'medium')
  await step($, 't1', 1, 'medium')
  await skill($, 'low')
  await step($, 't1', 2, 'low')
  expect(sent).toEqual(['max', 'medium', 'medium'])
})

test('a typed skill is held at the session level from its first request', async ($, on) => {
  const sent = engine(on)
  await step($, 't1', 0, 'xhigh')
  await end($, 't1')
  await skill($, 'low')
  await step($, 't2', 0, 'low')
  await step($, 't2', 1, 'low')
  await end($, 't2')
  await step($, 't3', 0, 'xhigh')
  expect(sent).toEqual(['xhigh', 'xhigh', 'xhigh', 'xhigh'])
})

test('a subagent is held at the level its own run began at', async ($, on) => {
  const sent = engine(on)
  await step($, 't1', 0, 'max')
  await step($, 'a1', 0, 'medium', 'agent-1')
  await skill($, 'low')
  await step($, 'a1', 1, 'low', 'agent-1')
  await end($, 'a1', 'agent-1')
  await step($, 't1', 1, 'max')
  expect(sent).toEqual(['max', 'medium', 'medium', 'max'])
})

test('a numeric budget and a request with no effort pass as they came', async ($, on) => {
  const sent = engine(on)
  await step($, 't1', 0, 'high')
  await step($, 't1', 1, 2048)
  await step($, 't1', 2)
  expect(sent).toEqual(['high', 2048, undefined])
})

test('GATE_INBOX_EFFORT_HOLD=off lets a skill lower the turn', async ($, on) => {
  const sent = engine(on, { GATE_INBOX_EFFORT_HOLD: 'off' })
  await step($, 't1', 0, 'max')
  await skill($, 'low')
  await step($, 't1', 1, 'low')
  expect(sent).toEqual(['max', 'low'])
})

test('a session locked by CLAUDE_CODE_EFFORT_LEVEL is left to the lock', async ($, on) => {
  const sent = engine(on, { CLAUDE_CODE_EFFORT_LEVEL: 'high' })
  await step($, 't1', 0, 'high')
  await command($, 'effort', 'max')
  await step($, 't1', 1, 'high')
  expect(sent).toEqual(['high', 'high'])
})

test('/effort <level> is reported to the board at once', async ($, on) => {
  engine(on, { GATE_INBOX_BIN: BIN })
  const reports = board(on)
  await step($, 't1', 0, 'max')
  await end($, 't1')
  await command($, 'effort', 'low')
  await settle()
  expect(reports).toEqual([{ effort: 'low' }])
})

test('/effort auto clears the pick, and the level it shows next is not saved', async ($, on) => {
  engine(on, { GATE_INBOX_BIN: BIN })
  const reports = board(on)
  await step($, 't1', 0, 'max')
  await end($, 't1')
  await command($, 'effort', 'auto')
  await step($, 't2', 0, 'high')
  await settle()
  expect(reports).toEqual([{ effort: '' }])
})

test('the /effort picker is reported from the next turn\'s first request', async ($, on) => {
  engine(on, { GATE_INBOX_BIN: BIN })
  const reports = board(on)
  await step($, 't1', 0, 'max')
  await end($, 't1')
  await command($, 'effort', '')
  await settle()
  expect(reports).toEqual([])
  await step($, 't2', 0, 'medium')
  await settle()
  expect(reports).toEqual([{ effort: 'medium', seen: true }])
})

test('the /model picker\'s effort slider is reported, a model named outright is not', async ($, on) => {
  engine(on, { GATE_INBOX_BIN: BIN })
  const reports = board(on)
  await step($, 't1', 0, 'max')
  await end($, 't1')
  await command($, 'model', 'sonnet')
  await step($, 't2', 0, 'high')
  await end($, 't2')
  await command($, 'model', '')
  await step($, 't3', 0, 'low')
  await settle()
  expect(reports).toEqual([{ effort: 'low', seen: true }])
})

test('a picker closed on the same level reports nothing', async ($, on) => {
  engine(on, { GATE_INBOX_BIN: BIN })
  const reports = board(on)
  await step($, 't1', 0, 'xhigh')
  await end($, 't1')
  await command($, 'effort', '')
  await step($, 't2', 0, 'xhigh')
  await settle()
  expect(reports).toEqual([])
})

test('a session that never changed its level reports nothing', async ($, on) => {
  engine(on, { GATE_INBOX_BIN: BIN })
  const reports = board(on)
  for (const turn of ['t1', 't2', 't3']) {
    await step($, turn, 0, 'high')
    await end($, turn)
  }
  await settle()
  expect(reports).toEqual([])
})

for (const [name, env] of [
  ['held', { GATE_INBOX_BIN: BIN }],
  ['with the hold off', { GATE_INBOX_BIN: BIN, GATE_INBOX_EFFORT_HOLD: 'off' }],
] as const) {
  test(`a skill, a typed skill and a subagent are never saved as the pick (${name})`, async ($, on) => {
    engine(on, env)
    const reports = board(on)
    await step($, 't1', 0, 'max')
    await skill($, 'low')
    await step($, 't1', 1, 'low')
    await step($, 'a1', 0, 'medium', 'agent-1')
    await end($, 'a1', 'agent-1')
    await end($, 't1')
    await command($, 'effort', '')
    await skill($, 'low')
    await step($, 't2', 0, 'low')
    await step($, 'a2', 0, 'medium', 'agent-2')
    await end($, 'a2', 'agent-2')
    await end($, 't2')
    await settle()
    expect(reports).toEqual([])
  })

  test(`every way to change the level is reported (${name})`, async ($, on) => {
    engine(on, env)
    const reports = board(on)
    await step($, 't1', 0, 'max')
    await end($, 't1')
    await command($, 'effort', 'high')
    await step($, 't2', 0, 'high')
    await end($, 't2')
    await command($, 'effort', '')
    await step($, 't3', 0, 'low')
    await end($, 't3')
    await command($, 'effort', 'auto')
    await settle()
    expect(reports).toEqual([{ effort: 'high' }, { effort: 'low', seen: true }, { effort: '' }])
  })
}

test('a level CLAUDE_CODE_EFFORT_LEVEL decides is never reported', async ($, on) => {
  engine(on, { GATE_INBOX_BIN: BIN, CLAUDE_CODE_EFFORT_LEVEL: 'high' })
  const reports = board(on)
  await step($, 't1', 0, 'high')
  await end($, 't1')
  await command($, 'effort', 'max')
  await command($, 'effort', 'auto')
  await command($, 'effort', '')
  await step($, 't2', 0, 'high')
  await settle()
  expect(reports).toEqual([])
})

test('CLAUDE_CODE_EFFORT_LEVEL=auto is a lock too', async ($, on) => {
  engine(on, { GATE_INBOX_BIN: BIN, CLAUDE_CODE_EFFORT_LEVEL: 'auto' })
  const reports = board(on)
  await step($, 't1', 0, 'high')
  await end($, 't1')
  await command($, 'effort', 'max')
  await settle()
  expect(reports).toEqual([])
})

test('a report that cannot run never breaks or holds a turn', async ($, on) => {
  const sent = engine(on, { GATE_INBOX_BIN: BIN })
  board(on, true)
  await step($, 't1', 0, 'max')
  await end($, 't1')
  await command($, 'effort', 'low')
  await command($, 'effort', '')
  await step($, 't2', 0, 'medium')
  await skill($, 'low')
  await step($, 't2', 1, 'low')
  await settle()
  expect(sent).toEqual(['max', 'medium', 'medium'])
})

test('a report waits on no write', async ($, on) => {
  const sent = engine(on, { GATE_INBOX_BIN: BIN })
  on('process.run', () => new Promise(() => {}))
  await command($, 'effort', 'low')
  await step($, 't1', 0, 'low')
  expect(sent).toEqual(['low'])
})

test('a session launched without the board binary reports nothing', async ($, on) => {
  engine(on)
  const reports = board(on)
  await command($, 'effort', 'low')
  await settle()
  expect(reports).toEqual([])
})
