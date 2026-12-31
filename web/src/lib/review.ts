import type { ChangeSet } from './worktree'

export interface Check {
  before: string
  after: string
  command: string
  exit_code: number
  completed: string
}

export interface ReviewSnapshot extends ChangeSet {
  checks: Check[]
  reviewed?: string
  diff_check?: string
}

export interface PatchLine {
  text: string
  old?: number
  next?: number
}

export interface Anchor extends PatchLine {
  path: string
  revision: string
  head: string
  digest: string
  context: string
}

export interface LineNote {
  id: string
  anchor: Anchor
  comment: string
  original?: Anchor
}

export function checkState(check: Check, revision: string) {
  if (!check.before || check.before !== check.after || check.before !== revision) return 'expired'
  if (check.exit_code < 0) return 'unknown'
  return check.exit_code === 0 ? 'passed' : 'failed'
}

// Count only lines inside unified hunks. A line of code beginning with ++
// or -- is still code. Paths, headers and no-newline markers have no anchor.
export function patchLines(patch: string): PatchLine[] {
  const rows: PatchLine[] = []
  let old = 0, next = 0, removed = 0, added = 0
  for (const text of patch.split('\n')) {
    const header = /^@@ -(\d+)(?:,(\d+))? \+(\d+)(?:,(\d+))? @@/.exec(text)
    if (header) {
      old = Number(header[1])
      removed = Number(header[2] ?? 1)
      next = Number(header[3])
      added = Number(header[4] ?? 1)
      rows.push({ text })
    } else if (text.startsWith('-') && removed > 0) {
      rows.push({ text, old: old++ })
      removed--
    } else if (text.startsWith('+') && added > 0) {
      rows.push({ text, next: next++ })
      added--
    } else if (text.startsWith(' ') && added > 0 && removed > 0) {
      rows.push({ text, old: old++, next: next++ })
      removed--
      added--
    } else if (text) {
      rows.push({ text })
    }
  }
  return rows
}

export async function makeAnchor(snap: ReviewSnapshot, path: string, rows: PatchLine[], at: number): Promise<Anchor> {
  const row = rows[at]
  if (!snap.revision || snap.truncated || !row || !(row.old || row.next) || row.text.length > 4096) throw new Error('Invalid review line')
  let digest = snap.revision
  if (globalThis.crypto?.subtle) {
    const data = await crypto.subtle.digest('SHA-256', new TextEncoder().encode(row.text))
    digest = Array.from(new Uint8Array(data), n => n.toString(16).padStart(2, '0')).join('')
  }
  const context = rows.slice(Math.max(0, at - 2), at + 3)
    .map(line => line === row ? line.text : line.text.slice(0, 250)).join('\n')
  return { ...row, context, path, head: snap.head, revision: snap.revision, digest }
}

export function matchesReview(anchor: Anchor, snap: ReviewSnapshot) {
  if (!snap.revision || snap.truncated || anchor.revision !== snap.revision || anchor.head !== snap.head) return false
  const file = snap.files.find(f => f.path === anchor.path)
  if (!file || file.binary || file.truncated) return false
  return patchLines(file.patch).some(line =>
    line.old === anchor.old && line.next === anchor.next && line.text === anchor.text)
}

export function reviewMessage(intro: string, notes: LineNote[]) {
  const blocks = notes.map(({ anchor, comment }, index) => {
    const location = { file: anchor.path, old_line: anchor.old, new_line: anchor.next, diff_line: anchor.text, digest: anchor.digest }
    return [`${index + 1}. ${comment}`, JSON.stringify(location)].join('\n')
  })
  return [intro, ...blocks].join('\n\n')
}
