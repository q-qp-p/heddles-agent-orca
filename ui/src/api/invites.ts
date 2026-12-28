/**
 * Client for self-service tenant invite links (/api/tenants/invites and /api/invites/{token}).
 */
import { failure } from './builder'
import { apiFetch } from './sse'

const enc = encodeURIComponent
const JSON_HEADERS = { 'Content-Type': 'application/json' }

export interface InviteSummary {
  id: string
  tenant?: string
  newTenant?: boolean
  budgetPerDayUSD?: string
  role: string
  maxUses: number
  uses: number
  expiresAt: string
  revoked?: boolean
  expired?: boolean
  exhausted?: boolean
  createdBy?: string
  createdAt: string
}

export interface CreatedInvite {
  invite: InviteSummary
  token: string
  url: string
}

export interface InvitePreview {
  valid: boolean
  reason?: string
  tenant?: string
  newTenant?: boolean
  role: string
  expiresAt: string
  authenticated: boolean
  user?: string
}

export interface CreateInvitePayload {
  tenant?: string
  newTenant?: boolean
  budgetPerDayUSD?: string
  role?: string
  expiresIn?: string
  maxUses?: number
}

export async function listInvites(): Promise<InviteSummary[]> {
  const res = await apiFetch('/api/tenants/invites', { method: 'GET' })
  if (!res.ok) throw await failure(res)
  const body = (await res.json()) as { invites?: InviteSummary[] }
  return body.invites ?? []
}

export async function createInvite(payload: CreateInvitePayload): Promise<CreatedInvite> {
  const res = await apiFetch('/api/tenants/invites', {
    method: 'POST',
    headers: JSON_HEADERS,
    body: JSON.stringify(payload),
  })
  if (!res.ok) throw await failure(res)
  return (await res.json()) as CreatedInvite
}

export async function revokeInvite(id: string): Promise<void> {
  const res = await apiFetch(`/api/tenants/invites/${enc(id)}`, { method: 'DELETE' })
  if (!res.ok) throw await failure(res)
}

export async function previewInvite(token: string): Promise<InvitePreview> {
  const res = await apiFetch(`/api/invites/${enc(token)}`, { method: 'GET' })
  if (!res.ok) throw await failure(res)
  return (await res.json()) as InvitePreview
}

export async function acceptInvite(token: string): Promise<{ tenant: string; namespace: string; role: string }> {
  const res = await apiFetch(`/api/invites/${enc(token)}/accept`, { method: 'POST' })
  if (!res.ok) throw await failure(res)
  return (await res.json()) as { tenant: string; namespace: string; role: string }
}

export interface AccessibleTenant {
  name: string
  namespace: string
  role: string
}

export async function listMyTenants(): Promise<{ current: string; tenants: AccessibleTenant[] }> {
  const res = await apiFetch('/api/tenants/mine', { method: 'GET' })
  if (!res.ok) throw await failure(res)
  const body = (await res.json()) as { current?: string; tenants?: AccessibleTenant[] }
  return { current: body.current ?? '', tenants: body.tenants ?? [] }
}

export async function switchTenant(tenant: string): Promise<{ tenant: string; namespace: string }> {
  const res = await apiFetch('/api/tenants/switch', {
    method: 'POST',
    headers: JSON_HEADERS,
    body: JSON.stringify({ tenant }),
  })
  if (!res.ok) throw await failure(res)
  return (await res.json()) as { tenant: string; namespace: string }
}
