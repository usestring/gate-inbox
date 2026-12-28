import type { Register } from 'claude-code'

// A board session relaunches on the model on its row, so a /model switch
// made inside the session would be undone by the next restart, wake or
// revive. This reports the switch to the board, which keeps it on the row:
// the model as it was asked for (an alias such as opus[1m] keeps its
// meaning), or "" for the default, which hands the row back to it. Only a
// switch the person made counts, by /model <name> or the picker: a fallback
// Claude Code made itself, a resume restoring the model, an SDK host and a
// subagent are never reported. The board checks the name is one the
// session's provider can launch on before keeping it.

type Runner = {
  process: { run: (argv: readonly string[], init?: { stdin?: string; timeoutMs?: number }) => Promise<unknown> }
}

// Runs a report once the one before it has, and resolves whatever it came
// to: reports run off the switch, so a failed or slow one never holds the
// session, and a later model never lands before an earlier one.
function report($: Runner, bin: string, after: Promise<unknown>, model: string): Promise<unknown> {
  return after
    .then(() => $.process.run([bin, 'hook', 'model-picked'], { stdin: JSON.stringify({ model }), timeoutMs: 15000 }))
    .catch(() => undefined)
}

export const register: Register = on => {
  let bin: string | undefined
  // The last report sent, which the next one runs after.
  let reported: Promise<unknown> = Promise.resolve()

  on('classic.PostModelSwitch', async ($, e, next) => {
    const result = await next(e)
    if (e.agent_id !== undefined || (e.source !== 'command' && e.source !== 'picker')) return result
    bin ??= ((await $.env.get('GATE_INBOX_BIN')) ?? '').trim()
    if (bin !== '') reported = report($, bin, reported, e.requested_model ?? '')
    return result
  })
}
