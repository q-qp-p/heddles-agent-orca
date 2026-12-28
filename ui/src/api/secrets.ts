/**
 * Client for write-only tenant-managed Secrets (/api/secrets).
 * Secret values are sent on PUT and are never returned by the API.
 */
import { failure } from './builder'
import { apiFetch } from './sse'

const enc = encodeURIComponent
const JSON_HEADERS = { 'Content-Type': 'application/json' }

export interface ManagedSecret {
  name: string
  namespace: string
  keys: string[]
  updatedAt?: string
  updatedBy?: string
  referencedBy?: string[]
}

export async function listSecrets(namespace = ''): Promise<ManagedSecret[]> {
  const q = namespace ? `?namespace=${enc(namespace)}` : ''
  const res = await apiFetch(`/api/secrets${q}`, { method: 'GET' })
  if (!res.ok) throw await failure(res)
  const body = (await res.json()) as { secrets?: ManagedSecret[] }
  return body.secrets ?? []
}

export async function putSecret(
  namespace: string,
  name: string,
  data: Record<string, string>,
  replace = false,
): Promise<ManagedSecret> {
  const res = await apiFetch(`/api/secrets/${enc(namespace)}/${enc(name)}`, {
    method: 'PUT',
    headers: JSON_HEADERS,
    body: JSON.stringify({ data, replace }),
  })
  if (!res.ok) throw await failure(res)
  return (await res.json()) as ManagedSecret
}

export async function deleteSecret(namespace: string, name: string): Promise<void> {
  const res = await apiFetch(`/api/secrets/${enc(namespace)}/${enc(name)}`, {
    method: 'DELETE',
  })
  if (!res.ok) throw await failure(res)
}
