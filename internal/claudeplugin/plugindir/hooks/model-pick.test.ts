import { expect, mock, test } from 'claude-code/testing'
import type { Engine } from 'claude-code/testing'
import type { On } from 'claude-code'

const BIN = '/opt/gate-inbox/bin/gate-inbox'

type Source = 'command' | 'picker' | 'sdk' | 'auto' | 'resume'

// The board beneath the plugins: what each `gate-inbox hook model-picked` was
// handed. fail makes every run reject, as a binary that cannot start does.
function board(on: On, env: Record<string, string> = { GATE_INBOX_BIN: BIN }, fail = false): unknown[] {
  const reports: unknown[] = []
  mock.env(on, env)
  on('classic.PostModelSwitch', () => ({}))
  on('process.run', (_$, e) => {
    if (fail) throw new Error('cannot start')
    expect(e.argv).toEqual([BIN, 'hook', 'model-picked'])
    reports.push(JSON.parse(e.init?.stdin ?? 'null'))
    return { value: { exitCode: 0, stdout: '', stderr: '', isStdoutTruncated: false, isStderrTruncated: false } }
  })
  return reports
}

async function switched($: Engine, requested: string | null, source: Source, agentId?: string): Promise<void> {
  await $.classic.PostModelSwitch({
    from_model: 'claude-opus-5-6',
    to_model: requested === null ? 'claude-opus-5-6' : 'claude-sonnet-5-6',
    requested_model: requested,
    source,
    context_tokens: 0,
    prompt_cache_warm: false,
    cache_ttl: '1h',
    estimated_cache_write_usd: 0,
    pricing: 'catalog',
    ...(agentId === undefined ? {} : { agent_id: agentId }),
  })
}

// Reports run off the switch; give them the moments they take to land.
async function settle(): Promise<void> {
  for (let i = 0; i < 100; i++) await Promise.resolve()
}

test('/model <name> and the picker are reported as asked for', async ($, on) => {
  const reports = board(on)
  await switched($, 'sonnet', 'command')
  await switched($, 'opus[1m]', 'picker')
  await settle()
  expect(reports).toEqual([{ model: 'sonnet' }, { model: 'opus[1m]' }])
})

test('a switch to the default clears the pick', async ($, on) => {
  const reports = board(on)
  await switched($, null, 'picker')
  await settle()
  expect(reports).toEqual([{ model: '' }])
})

test('a fallback, a resume, an SDK host and a subagent are never reported', async ($, on) => {
  const reports = board(on)
  await switched($, 'claude-sonnet-5-6', 'auto')
  await switched($, 'claude-opus-5-6', 'resume')
  await switched($, 'haiku', 'sdk')
  await switched($, 'haiku', 'command', 'agent-1')
  await settle()
  expect(reports).toEqual([])
})

test('a report that cannot run never breaks the switch', async ($, on) => {
  board(on, { GATE_INBOX_BIN: BIN }, true)
  await switched($, 'sonnet', 'command')
  await switched($, 'haiku', 'picker')
  await settle()
})

test('a session launched without the board binary reports nothing', async ($, on) => {
  const reports = board(on, {})
  await switched($, 'sonnet', 'command')
  await settle()
  expect(reports).toEqual([])
})
