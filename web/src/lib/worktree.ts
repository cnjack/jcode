export interface Worktree {
  id: string
  owner: string
  path: string
  source: string
  branch: string
  base: string
  created: string
  archived: boolean
  issue?: string
  review?: string
  check?: string
}

export interface WorktreePreview {
  plan: { base: string; branch: string; staged: number; unstaged: number; untracked: number }
  trees: Worktree[]
}

export interface ChangeFile {
  path: string
  status: string
  patch: string
  additions: number
  deletions: number
  binary: boolean
  truncated: boolean
}

export interface ChangeSet {
  session_id: string
  workspace: string
  repository: string
  head: string
  branch: string
  revision: string
  base_sha: string
  files: ChangeFile[]
  truncated: boolean
}

export type WorktreeAction =
  | { action: 'create'; base: string; branch: string }
  | { action: 'recycle' | 'restore'; id: string; owner: string }
  | { action: 'check' | 'review'; id: string; revision: string }
