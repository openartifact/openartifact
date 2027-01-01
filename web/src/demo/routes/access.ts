// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

import type {
  GetApiV1AdminAuditResponses,
  GetApiV1AdminProjectsSettingsResponses,
  GetApiV1AdminStorageResponses,
  GetApiV1GroupsByIdMembersResponses,
  GetApiV1GroupsResponses,
  GetApiV1PermissionTargetsByIdAssignmentsResponses,
  GetApiV1PermissionTargetsResponses,
  GetApiV1ProjectsByProjectGroupsResponses,
  GetApiV1ProjectsByProjectMembersResponses,
  GetApiV1ProjectsByProjectRepositoriesResponses,
  GetApiV1ProjectsByProjectResponses,
  GetApiV1ProjectsResponses,
  GetApiV1TokensResponses,
  GetApiV1UsersByIdGroupsResponses,
  GetApiV1UsersResponses,
  Group,
  PatchApiV1PermissionTargetsByIdResponses,
  PatchApiV1UsersByIdResponses,
  PostApiV1GroupsResponses,
  PostApiV1UsersResponses,
  User,
} from '../../api/generated/types.gen'
import type { DemoGroup, DemoPermissionTarget, DemoProject } from '../fixtures/people'
import { ago, uid } from '../fixtures/time'
import { failure, type DemoRequest, type DemoRoute, type Ok } from '../http'
import { matches, paginate, repoStats, repoView } from '../query'
import type { DemoState } from '../state'

function listUsers({ state, query }: DemoRequest): Ok<GetApiV1UsersResponses> {
  const rows = state.users.filter((u) => matches(`${u.username} ${u.full_name ?? ''} ${u.email ?? ''}`, query.get('q')))
  const perPage = Number(query.get('per_page')) || 20
  return { data: paginate(rows, query, 'per_page'), page: Number(query.get('page')) || 1, per_page: perPage, total: rows.length }
}

function createUser({ state, body }: DemoRequest): PostApiV1UsersResponses[201] | Response {
  const input = (body ?? {}) as User & { password?: string }
  if (!input.username) return failure(400, 'username is required', 'validation_failed')
  if (state.users.some((u) => u.username === input.username)) return failure(409, 'user already exists', 'conflict')
  const now = new Date().toISOString()
  const user: User = {
    id: uid('user', state.users.length + 100),
    username: input.username,
    email: input.email ?? null,
    full_name: input.full_name ?? null,
    disabled: false,
    must_change_password: true,
    has_local_password: typeof input.password === 'string' && input.password.length > 0,
    last_login_at: null,
    created_at: now,
    updated_at: now,
  }
  state.users.push(user)
  return user
}

function withUser(handler: (req: DemoRequest, user: User) => unknown): (req: DemoRequest) => unknown {
  return (req) => {
    const user = req.state.users.find((u) => u.id === req.params.id)
    return user ? handler(req, user) : failure(404, 'user not found', 'not_found')
  }
}

function updateUser(req: DemoRequest, user: User): Ok<PatchApiV1UsersByIdResponses> {
  const { disabled, must_change_password, email, full_name, password } = (req.body ?? {}) as User & { password?: string }
  if (typeof password === 'string' && password.length > 0) user.has_local_password = true
  Object.assign(
    user,
    Object.fromEntries(Object.entries({ disabled, must_change_password, email, full_name }).filter(([, v]) => v !== undefined)),
    { updated_at: new Date().toISOString() },
  )
  return user
}

function userGroups({ state }: DemoRequest, user: User): Ok<GetApiV1UsersByIdGroupsResponses> {
  return { data: state.groups.filter((g) => g.members.includes(user.username ?? '')).map(groupView) }
}

const groupView = ({ members: _members, ...group }: DemoGroup): Group => group

function withGroup(handler: (req: DemoRequest, group: DemoGroup) => unknown): (req: DemoRequest) => unknown {
  return (req) => {
    const group = req.state.groups.find((g) => g.id === req.params.id)
    return group ? handler(req, group) : failure(404, 'group not found', 'not_found')
  }
}

function createGroup({ state, body }: DemoRequest): PostApiV1GroupsResponses[201] | Response {
  const input = (body ?? {}) as Group
  if (!input.name) return failure(400, 'name is required', 'validation_failed')
  if (state.groups.some((g) => g.name === input.name)) return failure(409, 'group already exists', 'conflict')
  const now = new Date().toISOString()
  const group: DemoGroup = { id: uid('group', state.groups.length + 100), name: input.name, description: input.description ?? null, created_at: now, updated_at: now, members: [] }
  state.groups.push(group)
  return groupView(group)
}

function groupMembers({ state }: DemoRequest, group: DemoGroup): Ok<GetApiV1GroupsByIdMembersResponses> {
  return {
    members: group.members.map((username) => ({ user_id: state.users.find((u) => u.username === username)?.id, username, role: 'member' })),
  }
}

function projectView(state: DemoState, p: DemoProject): Ok<GetApiV1ProjectsByProjectResponses> {
  const { members: _members, groups: _groups, ...project } = p
  return {
    ...project,
    owner_id: state.users.find((u) => u.username === p.members.find((m) => m.role === 'owner')?.username)?.id ?? null,
    my_role: p.members.find((m) => m.username === 'admin')?.role,
    repository_count: state.repositories.filter((r) => r.project === p.name).length,
  }
}

function listProjects({ state, query }: DemoRequest): Ok<GetApiV1ProjectsResponses> {
  const visible = query.get('all') === 'true' ? state.projects : state.projects.filter((p) => p.members.some((m) => m.username === 'admin'))
  const size = (p: DemoProject, proxy: boolean) =>
    state.repositories.filter((r) => r.project === p.name && r.repo_type !== 'group' && (r.repo_type === 'proxy') === proxy).reduce((n, r) => n + repoStats(state, r).size_bytes, 0)
  return {
    can_create: true,
    projects: visible.map((p) => ({ ...projectView(state, p), member_count: p.members.length, usage: { size_bytes: size(p, false), cache_size_bytes: size(p, true) } })),
  }
}

function withProject(handler: (req: DemoRequest, project: DemoProject) => unknown): (req: DemoRequest) => unknown {
  return (req) => {
    const project = req.state.projects.find((p) => p.name === req.params.project)
    return project ? handler(req, project) : failure(404, 'project not found', 'not_found')
  }
}

function projectRepositories({ state, query }: DemoRequest, project: DemoProject): Ok<GetApiV1ProjectsByProjectRepositoriesResponses> {
  const repos = state.repositories.filter((r) => r.project === project.name)
  return { total: repos.length, repositories: paginate(repos, query).map((r) => repoView(state, r)) }
}

function projectMembers({ state }: DemoRequest, project: DemoProject): Ok<GetApiV1ProjectsByProjectMembersResponses> {
  return {
    members: project.members.map((m, i) => ({
      id: uid('project', 1000 + i),
      project_id: project.id,
      user_id: state.users.find((u) => u.username === m.username)?.id,
      username: m.username,
      role: m.role,
      created_at: project.created_at,
    })),
  }
}

function projectGroups({ state }: DemoRequest, project: DemoProject): Ok<GetApiV1ProjectsByProjectGroupsResponses> {
  return {
    groups: project.groups.map((g) => ({
      project_id: project.id,
      group_id: state.groups.find((x) => x.name === g.name)?.id,
      group_name: g.name,
      role: g.role,
      created_at: project.created_at,
    })),
  }
}

function listTokens({ state, query }: DemoRequest): Ok<GetApiV1TokensResponses> {
  const before = query.get('expires_before')
  const rows = state.tokens.filter(
    (tok) =>
      (!query.get('type') || tok.type === query.get('type')) &&
      (!query.get('project') || tok.project === query.get('project')) &&
      (!before || (tok.expires_at !== undefined && tok.expires_at < before)) &&
      matches(`${tok.name} ${tok.owner}`, query.get('q')),
  )
  const limit = Number(query.get('limit')) || 20
  return { tokens: paginate(rows, query), total: rows.length, page: Number(query.get('page')) || 1, limit }
}

function listAudit({ state, query }: DemoRequest): Ok<GetApiV1AdminAuditResponses> {
  const rows = state.audit.filter(
    (e) => (!query.get('actor') || e.actor_name === query.get('actor')) && (!query.get('action') || e.action === query.get('action')),
  )
  const perPage = Number(query.get('per_page')) || 50
  return { data: rows.slice(0, perPage), per_page: perPage, has_more: false, total: rows.length, total_exact: true }
}

function storage({ state }: DemoRequest): Ok<GetApiV1AdminStorageResponses> {
  return {
    total: 0,
    items: [],
    primary: {
      name: 'primary',
      kind: 's3',
      source: 'config',
      location: { bucket: 'acme-artifacts', region: 'eu-central-1' },
      status: 'healthy',
      last_checked_at: ago(0.2),
      usage: { blob_count: state.files.length, size_bytes: state.files.reduce((n, f) => n + f.size, 0) },
    },
  }
}

function permissionAssignments({ state }: DemoRequest, target: DemoPermissionTarget): Ok<GetApiV1PermissionTargetsByIdAssignmentsResponses> {
  return {
    data: target.assignments.map((a) => {
      const principal = a.principal_type === 'user' ? state.users.find((u) => u.username === a.name) : state.groups.find((g) => g.name === a.name)
      return { principal_type: a.principal_type, principal_id: principal?.id ?? '', principal_name: a.name }
    }),
  }
}

const ACTIONS = ['read', 'write', 'delete', 'manage', 'annotate', 'security_read'] as const
const SEEDED_TARGETS = ['admin-all', 'anonymous-read']

/** Drops the assignments a deleted user or group leaves behind: the type is part of the match, a group and a user can share a name. */
function dropAssignments(state: DemoState, principal_type: 'user' | 'group', name: string | undefined): void {
  for (const target of state.permissionTargets) {
    target.assignments = target.assignments.filter((a) => !(a.principal_type === principal_type && a.name === name))
  }
}

function withTarget(handler: (req: DemoRequest, target: DemoPermissionTarget) => unknown): (req: DemoRequest) => unknown {
  return (req) => {
    const target = req.state.permissionTargets.find((p) => p.id === req.params.id)
    return target ? handler(req, target) : failure(404, 'permission target not found', 'not_found')
  }
}

type TargetPatch = Partial<Pick<DemoPermissionTarget, 'name' | 'repository_filter' | 'path_pattern' | 'actions'>>

function updateTarget({ state, body }: DemoRequest, target: DemoPermissionTarget): Ok<PatchApiV1PermissionTargetsByIdResponses> | Response {
  if (SEEDED_TARGETS.includes(target.name ?? '')) {
    return failure(409, 'the built-in admin-all and anonymous-read permission targets cannot be changed or deleted', 'conflict')
  }
  const patch = (body ?? {}) as TargetPatch
  const name = patch.name?.trim()
  if (patch.name !== undefined && !name) return failure(400, 'name is required', 'validation_failed')
  for (const field of ['repository_filter', 'path_pattern'] as const) {
    if (patch[field] === '') return failure(400, `${field} is required (use '*' to match everything)`, 'validation_failed')
  }
  if (patch.actions !== undefined) {
    const bad = patch.actions.find((a) => !ACTIONS.includes(a))
    if (patch.actions.length === 0) return failure(400, 'actions must contain at least one of read, write, delete, manage, annotate, security_read', 'validation_failed')
    if (bad) return failure(400, `invalid action: ${bad}; must be one of read, write, delete, manage, annotate, security_read`, 'validation_failed')
  }
  const actions = patch.actions ?? target.actions ?? []
  if (actions.includes('security_read') && !['*', '.*'].includes(patch.path_pattern ?? target.path_pattern ?? '')) {
    return failure(400, "security_read needs path_pattern '*': security results cannot be limited to a path", 'validation_failed')
  }
  if (name && state.permissionTargets.some((p) => p !== target && p.name === name)) {
    return failure(409, 'a permission target with this name already exists', 'conflict')
  }
  Object.assign(
    target,
    Object.fromEntries(
      Object.entries({ name, repository_filter: patch.repository_filter, path_pattern: patch.path_pattern, actions: patch.actions }).filter(([, v]) => v !== undefined),
    ),
    { updated_at: new Date().toISOString() },
  )
  const { assignments: _assignments, ...view } = target
  return view
}

/** The user or group an assignment request names, or the refusal the server sends for a malformed or unknown principal. */
function principalOf(state: DemoState, type: unknown, id: unknown): { name: string } | Response {
  if (type !== 'user' && type !== 'group') return failure(400, "principal_type must be 'user' or 'group'", 'validation_failed')
  if (typeof id !== 'string' || !id) return failure(400, 'principal_id must be a user or group id', 'validation_failed')
  const found = type === 'user' ? state.users.find((u) => u.id === id)?.username : state.groups.find((g) => g.id === id)?.name
  return found ? { name: found } : failure(404, `${type} not found`, 'not_found')
}

function assign({ state, body }: DemoRequest, target: DemoPermissionTarget): Response | undefined {
  const { principal_type, principal_id } = (body ?? {}) as { principal_type?: string; principal_id?: string }
  const principal = principalOf(state, principal_type, principal_id)
  if (principal instanceof Response) return principal
  if (!target.assignments.some((a) => a.principal_type === principal_type && a.name === principal.name)) {
    target.assignments.push({ principal_type: principal_type as 'user' | 'group', name: principal.name })
  }
}

function unassign({ state, query }: DemoRequest, target: DemoPermissionTarget): Response | undefined {
  const type = query.get('principal_type')
  const principal = principalOf(state, type, query.get('principal_id'))
  if (principal instanceof Response) return principal
  const held = (a: DemoPermissionTarget['assignments'][number]) => a.principal_type === type && a.name === principal.name
  // Whoever holds `manage` is an admin: the last such assignment stays.
  const remaining = state.permissionTargets.filter((p) => p.actions?.includes('manage')).flatMap((p) => p.assignments.filter((a) => p !== target || !held(a)))
  if (target.actions?.includes('manage') && target.assignments.some(held) && remaining.length === 0) {
    return failure(409, 'cannot remove the last enabled admin', 'conflict')
  }
  target.assignments = target.assignments.filter((a) => !held(a))
}

export const accessRoutes: DemoRoute[] = [
  ['GET', '/api/v1/users', listUsers],
  ['POST', '/api/v1/users', createUser],
  ['PATCH', '/api/v1/users/:id', withUser(updateUser)],
  [
    'DELETE',
    '/api/v1/users/:id',
    withUser(({ state }, user) => {
      state.users = state.users.filter((u) => u !== user)
      dropAssignments(state, 'user', user.username)
    }),
  ],
  ['GET', '/api/v1/users/:id/groups', withUser(userGroups)],
  ['GET', '/api/v1/users/:id/sso-login', withUser(() => ({ login: null }))],
  ['GET', '/api/v1/groups', ({ state }): Ok<GetApiV1GroupsResponses> => ({ data: state.groups.map(groupView) })],
  ['POST', '/api/v1/groups', createGroup],
  [
    'DELETE',
    '/api/v1/groups/:id',
    withGroup(({ state }, group) => {
      state.groups = state.groups.filter((g) => g !== group)
      dropAssignments(state, 'group', group.name)
    }),
  ],
  ['GET', '/api/v1/groups/:id/members', withGroup(groupMembers)],
  [
    'GET',
    '/api/v1/permission-targets',
    ({ state }): Ok<GetApiV1PermissionTargetsResponses> => ({ data: state.permissionTargets.map(({ assignments: _assignments, ...target }) => target) }),
  ],
  ['PATCH', '/api/v1/permission-targets/:id', withTarget(updateTarget)],
  ['GET', '/api/v1/permission-targets/:id/assignments', withTarget(permissionAssignments)],
  ['POST', '/api/v1/permission-targets/:id/assignments', withTarget(assign)],
  ['DELETE', '/api/v1/permission-targets/:id/assignments', withTarget(unassign)],
  ['GET', '/api/v1/projects', listProjects],
  ['GET', '/api/v1/projects/:project', withProject((req, p) => projectView(req.state, p))],
  ['GET', '/api/v1/projects/:project/repositories', withProject(projectRepositories)],
  ['GET', '/api/v1/projects/:project/members', withProject(projectMembers)],
  ['GET', '/api/v1/projects/:project/groups', withProject(projectGroups)],
  ['GET', '/api/v1/admin/projects/settings', (): Ok<GetApiV1AdminProjectsSettingsResponses> => ({ self_create: false })],
  ['GET', '/api/v1/tokens', listTokens],
  ['GET', '/api/v1/admin/audit', listAudit],
  ['GET', '/api/v1/admin/storage', storage],
]
