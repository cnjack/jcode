export interface RoleTarget {
  role: string
  provider?: string
  model?: string
  status: string
  source: string
  context?: number
  effort?: string
  tool_call?: boolean
}

export interface ModelProfile {
  version: number
  revision: number
  mode: string
  stale?: boolean
  roles: RoleTarget[]
  tools: Array<{ name: string; source: string; exposure: string; approval: string }>
  disabled: string[]
}

export function followingRoles(profile: ModelProfile) {
  return profile.roles.filter(row => row.source === 'main' && row.role !== 'main')
}

export function roleRef(row: RoleTarget) {
  return row.provider && row.model ? row.provider + '/' + row.model : ''
}
