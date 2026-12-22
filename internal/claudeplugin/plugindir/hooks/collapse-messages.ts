import type { Register } from 'claude-code'

// Gate Inbox types each message into the pane as a header, a body between a
// <gi-NONCE> tag pair (<gi-notice-NONCE> for a board notice, <gi-ext-NONCE>
// for an extension), and sometimes a spawner paragraph, a relay attestation
// and a seal line. Transcripts from before the tags hold a pair of
// ----KIND-...---- fences instead. This draws that row as one line; ctrl+o
// (expanded) shows it whole.
//
// Only the drawing changes. The text the model reads stays exactly as sent:
// a mod's prompt.submit runs before the UserPromptSubmit hooks, and
// `hook prompt-submit` checks the seal over that exact text, so a rewrite
// would mark every message unverified.

const FENCE =
  /(----(CROSS-SESSION-MESSAGE|GATE-INBOX-NOTICE|EXTENSION-MESSAGE)-[^\n]*?----)\r?\n([\s\S]*?)\r?\n\1/
const TAG = /<gi-((?:notice|ext)-)?([A-Z2-7]{8})>\r?\n([\s\S]*?)\r?\n<\/gi-\1\2>/
const KIND: Record<string, string> = {
  'notice-': 'GATE-INBOX-NOTICE',
  'ext-': 'EXTENSION-MESSAGE',
  '': 'CROSS-SESSION-MESSAGE',
}
const AGENT = /"([^"\n]*)" \((?:session )?([A-Za-z0-9_-]+)\)/
const EXTENSION = /(?:From the|Extension) "([^"\n]*)"/
const SENT = /(?<![\d:])(\d\d:\d\d)(?!\d)/
const PASTE = /^\s*<pasted_content[^>]*>\s*([\s\S]*?)\s*<\/pasted_content[^>]*>\s*$/
const BODY_CHARS = 120
// A batch types each message under its own "[gate-inbox i/N]" header; the row
// draws the first and counts the rest, which ctrl+o shows.
const BATCH = /^\[gate-inbox \d+\/(\d+)\]/m

export type Summary = { label: string; body: string; isFromParent: boolean }

// wrapped is the first tagged or fenced body in text, with its kind as the
// fence names it.
function wrapped(text: string): { index: number; whole: string; kind: string; inner: string } | null {
  const tag = TAG.exec(text)
  const fence = FENCE.exec(text)
  if (tag && (!fence || tag.index < fence.index)) {
    return { index: tag.index, whole: tag[0], kind: KIND[tag[1] ?? ''], inner: tag[3] ?? '' }
  }
  return fence ? { index: fence.index, whole: fence[0], kind: fence[2], inner: fence[3] ?? '' } : null
}

// summarize is the one line a Gate Inbox message reads as, or null for any
// other prompt.
export function summarize(raw: string): Summary | null {
  const text = raw.replace(PASTE, '$1')
  const found = wrapped(text)
  if (!found || !text.includes('[gate-inbox')) {
    return null
  }
  const { whole, kind, inner } = found
  const header = text.slice(0, found.index)
  const after = text.slice(found.index + whole.length)
  const time = SENT.exec(header)?.[1]
  const more = Number(BATCH.exec(header)?.[1] ?? 1) - 1

  let who: string
  if (kind === 'GATE-INBOX-NOTICE') {
    who = 'notice'
  } else if (kind === 'EXTENSION-MESSAGE') {
    who = `ext ${EXTENSION.exec(header)?.[1] ?? '?'}`
  } else {
    const agent = AGENT.exec(header)
    who = agent ? `${agent[1]} (${agent[2]})` : 'agent'
  }

  const flat = inner.replace(/\s+/g, ' ').trim()
  const body = flat.length > BODY_CHARS ? `${flat.slice(0, BODY_CHARS - 1)}…` : flat

  return {
    label: `⇄ ${who}${time ? ` ${time}` : ''}${more > 0 ? ` +${more} more` : ''}`,
    body,
    isFromParent: after.includes('session that spawned you') || header.includes('from your parent'),
  }
}

export const register: Register = on => {
  on('ui.render', { component: 'UserMessage' }, ($, e, next) => {
    if (e.props.isExpanded) {
      return next(e)
    }
    const summary = summarize(e.props.text)
    if (!summary) {
      return next(e)
    }
    const { Box, Text } = $.ui.resolve(e)
    return Box({
      children: Text({
        dimColor: true,
        wrap: 'truncate-end',
        children: [
          Text({ color: 'cyan', children: summary.label }),
          summary.isFromParent ? ' ↑parent' : '',
          ` · ${summary.body}`,
        ],
      }),
    })
  })
}
