import { describe, expect, it } from 'vitest'
import { patchLines, makeAnchor, matchesReview, reviewMessage, checkState } from './review'
import type { ReviewSnapshot } from './review'

const patch = '--- a/src/a\n+++ b/src/a\n@@ -1,2 +1,3 @@\n common\n---old\n+++new\n+++new\n\\ No newline at end of file\n@@ -10 +11,0 @@\n-only old\n'
const snap: ReviewSnapshot = {
  session_id: 's', repository: 'repo', workspace: '/repo', branch: 'main', base_sha: 'a', head: 'b', revision: 'abc', checks: [], truncated: false,
  files: [{ path: 'src/a', patch, additions: 2, deletions: 2, binary: false, truncated: false, status: 'M' }],
}

describe('review line identity', () => {
  it('parses unified hunks with deletions, repeated text, and content like metadata', () => {
    expect(patchLines(patch).filter(r => r.old || r.next)).toEqual([
      { text: ' common', old: 1, next: 1 }, { text: '---old', old: 2 },
      { text: '+++new', next: 2 }, { text: '+++new', next: 3 }, { text: '-only old', old: 10 },
    ])
  })
  it('never moves a note on a partial, renamed or changed snapshot', async () => {
    const original = await makeAnchor(snap, 'src/a', patchLines(patch), 6)
    expect(original.next).toBe(3)
    expect(matchesReview(original, snap)).toBe(true)
    expect(matchesReview(original, { ...snap, revision: 'another' })).toBe(false)
    for (const change of [{ path: 'src/new' }, { binary: true }, { truncated: true }, { patch: patch.replace('+++new\n+++new','+++new') }]) {
      expect(matchesReview(original, { ...snap, files: [{ ...snap.files[0], ...change }] })).toBe(false)
    }
    const moved = { ...original, path: 'other', next: 4 }
    const result = reviewMessage('review', [{ id: 'b', anchor: moved, original, comment: 'first' }, { id: 'a', anchor: original, comment: 'last' }])
    expect(result.indexOf('first')).toBeLessThan(result.indexOf('last'))
    expect(result).toContain('"new_line":4')
    expect(result).not.toContain('---old')
  })
  it('will not anchor file headers, unavailable revisions, or oversized lines', async () => {
    await expect(makeAnchor(snap, 'src/a', patchLines(patch), 1)).rejects.toThrow()
    await expect(makeAnchor({ ...snap, revision: '' }, 'src/a', patchLines(patch), 4)).rejects.toThrow()
    await expect(makeAnchor(snap, 'src/a', [{ next: 1, text: '+'.repeat(4097) }], 0)).rejects.toThrow()
  })
  it('requires an observed success before and after the same content revision', () => {
    const check = { before: 'a', after: 'a', exit_code: 0, completed: 'now', command: 'go test ./...' }
    expect(checkState(check, 'a')).toBe('passed')
    expect(checkState(check, 'b')).toBe('expired')
    expect(checkState({ ...check, after: 'b' }, 'b')).toBe('expired')
    expect(checkState({ ...check, exit_code: 1 }, 'a')).toBe('failed')
    expect(checkState({ ...check, exit_code: -1 }, 'a')).toBe('unknown')
  })
})
