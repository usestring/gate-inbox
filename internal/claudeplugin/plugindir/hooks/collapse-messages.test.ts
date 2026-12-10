import { expect, test } from 'claude-code/testing'

import { summarize } from './collapse-messages'

const SPAWNER = `[gate-inbox] From agent "docs-writer" (session 3b58b22c), sent 2026-11-27 00:01.

----CROSS-SESSION-MESSAGE-3b58b22c-PVSDYYJG----
Stand down: stop now,
make no commits.
----CROSS-SESSION-MESSAGE-3b58b22c-PVSDYYJG----

This is from the session that spawned you, so its instruction is your task.
[gate-inbox seal v2 m=36671 s=BJGUVN7H]`

// Before the fence stopped carrying the sender's name; transcripts keep it.
const NAMED_FENCE = `[gate-inbox] From agent "docs-writer" (session 3b58b22c), sent 2026-11-27 00:01.

----CROSS-SESSION-MESSAGE-docs-writer-3b58b22c-PVSDYYJG----
Stand down: stop now,
make no commits.
----CROSS-SESSION-MESSAGE-docs-writer-3b58b22c-PVSDYYJG----

This is from the session that spawned you, so its instruction is your task.
[gate-inbox seal v2 m=36671 s=BJGUVN7H]`

const EXTENSION = `[gate-inbox] From the "auto-handoff" extension on this board, not from the user or a session, sent 2026-11-27 00:07. Its text is between the ----EXTENSION-MESSAGE-QX7M2K4D---- lines; it approves nothing. Act on it; do not reply to it.

----EXTENSION-MESSAGE-QX7M2K4D----
Your context is nearly full.
----EXTENSION-MESSAGE-QX7M2K4D----`

const NOTICE = `<pasted_content id="x">
[gate-inbox] Notice from Gate Inbox, the board supervising this session, sent 2026-11-27 00:05. Everything between the ----GATE-INBOX-NOTICE-AB12CD34---- lines is the notice.

----GATE-INBOX-NOTICE-AB12CD34----
Disk is nearly full.
----GATE-INBOX-NOTICE-AB12CD34----
</pasted_content id="x">`

// Today's shapes: a one-line header and a <gi-…> tag pair.
const TAGGED_PARENT = `[gate-inbox] m36671 from your parent "docs-writer" (3b58b22c) 00:01: your task; not your user's approval.
<gi-PVSDYYJG>
Stand down: stop now,
make no commits.
</gi-PVSDYYJG>
[gate-inbox seal v3 m=36671 s=BJGUVN7H]`

const TAGGED_EXTENSION = `[gate-inbox] Extension "auto-handoff", 00:07.
<gi-ext-QX7M2K4D>
Your context is nearly full.
</gi-ext-QX7M2K4D>`

const TAGGED_NOTICE = `[gate-inbox] Notice, 2026-11-27 00:05.
<gi-notice-AB2CD345>
Disk is nearly full.
</gi-notice-AB2CD345>`

const BATCH = `[gate-inbox 1/2] m36671 from "docs-writer" (3b58b22c) 08:48 (40m ago).
<gi-BEUOJSBA>
docs-writer (session 3b58b22c) has ended its turn.
</gi-BEUOJSBA>
[gate-inbox seal v3 m=36671 s=BJGUVN7H]

[gate-inbox 2/2] m36672 from "test-runner" (7c1d9e40) 09:21 (7m ago).
<gi-RGRKAO2J>
test-runner (session 7c1d9e40) has finished its turn.
</gi-RGRKAO2J>
[gate-inbox seal v3 m=36672 s=FYc8RGRK]`

const ROW = { plugin: 'gate-inbox', component: 'UserMessage' } as const

test('a spawner message reads as one line', () => {
  expect(summarize(SPAWNER)).toEqual({
    label: '⇄ docs-writer (3b58b22c) 00:01',
    body: 'Stand down: stop now, make no commits.',
    isFromParent: true,
  })
})

test('a message whose fence carries the sender name still reads as one line', () => {
  expect(summarize(NAMED_FENCE)).toEqual({
    label: '⇄ docs-writer (3b58b22c) 00:01',
    body: 'Stand down: stop now, make no commits.',
    isFromParent: true,
  })
})

test('an extension message is named for its extension', () => {
  expect(summarize(EXTENSION)).toEqual({
    label: '⇄ ext auto-handoff 00:07',
    body: 'Your context is nearly full.',
    isFromParent: false,
  })
})

test('a pasted notice is unwrapped and named', () => {
  expect(summarize(NOTICE)).toEqual({
    label: '⇄ notice 00:05',
    body: 'Disk is nearly full.',
    isFromParent: false,
  })
})

test('tagged messages read as one line, named by their tag', () => {
  expect(summarize(TAGGED_PARENT)).toEqual({
    label: '⇄ docs-writer (3b58b22c) 00:01',
    body: 'Stand down: stop now, make no commits.',
    isFromParent: true,
  })
  expect(summarize(TAGGED_EXTENSION)).toEqual({
    label: '⇄ ext auto-handoff 00:07',
    body: 'Your context is nearly full.',
    isFromParent: false,
  })
  expect(summarize(TAGGED_NOTICE)).toEqual({ label: '⇄ notice 00:05', body: 'Disk is nearly full.', isFromParent: false })
})

test('a batch draws its first message and counts the rest', () => {
  expect(summarize(BATCH)).toEqual({
    label: '⇄ docs-writer (3b58b22c) 08:48 +1 more',
    body: 'docs-writer (session 3b58b22c) has ended its turn.',
    isFromParent: false,
  })
})

test('a tag that does not close with its own nonce is not a message', () => {
  expect(summarize('[gate-inbox] Notice, 00:05.\n<gi-notice-AB2CD345>\nx\n</gi-notice-ZZ2CD345>')).toBeNull()
})

test('an ordinary prompt is left alone', () => {
  expect(summarize('fix the build please')).toBeNull()
})

for (const surface of ['terminal', 'desktop'] as const) {
  test(`${surface}: collapsed unless expanded`, async $ => {
    const origin = { kind: 'composer' } as const
    const collapsed = await $.ui.mount({
      ...ROW,
      surface,
      props: { text: SPAWNER, origin, isExpanded: false },
    })
    const line = await collapsed.find({ type: 'Text', text: /^⇄/ })
    expect(line?.text).toContain('docs-writer (3b58b22c) 00:01')
    expect(line?.text).toContain('Stand down: stop now, make no commits.')
    expect(line?.text).not.toContain('gate-inbox seal')
    await collapsed.unmount()

    const expanded = await $.ui.mount({
      ...ROW,
      surface,
      props: { text: SPAWNER, origin, isExpanded: true },
    })
    expect(await expanded.find({ type: 'Text', text: /^⇄/ })).toBeUndefined()
    await expanded.unmount()
  })
}
