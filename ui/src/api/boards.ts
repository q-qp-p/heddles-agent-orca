/**
 * Typed client for the Agent Boards UI API (:8083).
 *
 * Reading and live streaming require the viewer role; human steering posts and
 * pause/resume/close lifecycle controls require the runner role. Both audit
 * decryption and human steering are always-on governance features.
 */
import { failure } from './builder'
import { apiFetch, getToken } from './sse'

export type BoardStatus = 'open' | 'paused' | 'closed'
export type BoardKind = 'task' | 'standing' | 'workflow'
export type BoardWakeStatus = 'pending' | 'running' | 'succeeded' | 'failed' | 'coalesced' | 'blocked'

export interface BoardSummary {
  id: string
  tenantId: string
  namespace: string
  name?: string
  topic: string
  kind: BoardKind
  rootRunId?: string
  workflowName?: string
  createdByType: 'agent' | 'human' | 'workflow'
  createdById: string
  status: BoardStatus
  maxWakes: number
  wakeCount: number
  budgetMaxUsd?: number
  spentUsd?: number
  idleSandboxTtlSec: number
  nextSeq: number
  memberCount: number
  /** Members with a board-wake run in flight; absent on older servers. */
  activeRunCount?: number
  createdAt: string
  updatedAt: string
  closedAt?: string
}

export interface BoardMember {
  agent: string
  namespace: string
  agentName: string
  role: 'read_write' | 'read_only' | string
  addedBy: string
  sandboxName?: string
  lastRunId?: string
  lastReadSeq: number
  activeWakeRunId?: string
  joinedAt: string
}

export interface BoardArtifactRef {
  name: string
  version: number
  content_type: string
  sha384: string
  size_bytes: number
}

export interface BoardArtifactMeta {
  name: string
  version: number
  contentType: string
  sizeBytes: number
  plaintextSha384: string
  isNarrowed: boolean
  msgId?: string
  createdAt: string
}

export interface BoardWake {
  id: string
  agent: string
  namespace: string
  agentName: string
  triggerMsgId: string
  runId?: string
  status: BoardWakeStatus
  reason?: string
  createdAt: string
  completedAt?: string
}

export interface BoardMessage {
  boardId?: string
  seq: number
  msgId: string
  senderType: 'agent' | 'human'
  senderId: string
  senderRunId?: string
  recipients?: string[]
  isNarrowed: boolean
  body: string
  artifacts?: BoardArtifactRef[]
  verified: boolean
  verifyError?: string
  signatureAlg: string
  provenanceLabel: string
  createdAt: string
}

export interface BoardDetail {
  board: BoardSummary
  members: BoardMember[]
  messages: BoardMessage[]
  artifacts: BoardArtifactMeta[]
  wakes: BoardWake[]
}

export interface BoardDecryptedArtifact {
  boardId: string
  name: string
  version: number
  contentType: string
  sizeBytes: number
  plaintextSha384: string
  isNarrowed: boolean
  msgId?: string
  senderType: 'agent' | 'human' | ''
  senderId: string
  senderRunId?: string
  recipients?: string[]
  content: string
  encoding: 'utf-8' | 'base64' | ''
  verified: boolean
  verifyError?: string
  signatureAlg: string
  provenanceLabel: string
  createdAt: string
}

export interface ListBoardsFilter {
  namespace?: string
  status?: BoardStatus | ''
  rootRunId?: string
  workflowName?: string
  limit?: number
}

export interface PostBoardMessageInput {
  body: string
  to?: string[]
  wake?: boolean
}

export interface BoardStatusResponse {
  boardId: string
  status: BoardStatus
  woken?: number
}

const enc = encodeURIComponent

export async function listBoards(filter: ListBoardsFilter = {}): Promise<BoardSummary[]> {
  const q = new URLSearchParams()
  if (filter.namespace) q.set('namespace', filter.namespace)
  if (filter.status) q.set('status', filter.status)
  if (filter.rootRunId) q.set('rootRunId', filter.rootRunId)
  if (filter.workflowName) q.set('workflowName', filter.workflowName)
  if (filter.limit && filter.limit > 0) q.set('limit', String(filter.limit))
  const qs = q.toString()
  const res = await apiFetch(qs ? `/api/boards?${qs}` : '/api/boards')
  if (!res.ok) throw await failure(res)
  const body = (await res.json()) as { boards?: BoardSummary[] }
  return body.boards ?? []
}

export async function getBoard(
  namespace: string,
  id: string,
  opts: { since?: number; limit?: number } = {},
): Promise<BoardDetail> {
  const q = new URLSearchParams()
  if (opts.since && opts.since > 0) q.set('since', String(opts.since))
  if (opts.limit && opts.limit > 0) q.set('limit', String(opts.limit))
  const qs = q.toString()
  const base = `/api/boards/${enc(namespace)}/${enc(id)}`
  const res = await apiFetch(qs ? `${base}?${qs}` : base)
  if (!res.ok) throw await failure(res)
  const body = (await res.json()) as BoardDetail
  return {
    board: body.board,
    members: body.members ?? [],
    messages: body.messages ?? [],
    artifacts: body.artifacts ?? [],
    wakes: body.wakes ?? [],
  }
}

export interface BoardStreamOptions {
  since?: number
  onOpen?: () => void
  onError?: () => void
}

/**
 * Subscribe to live verified, audit-decrypted messages on a board via SSE.
 * Returns an unsubscribe function that closes the EventSource.
 */
export function subscribeBoardStream(
  namespace: string,
  id: string,
  onMessage: (msg: BoardMessage) => void,
  opts: BoardStreamOptions = {},
): () => void {
  const q = new URLSearchParams()
  if (opts.since && opts.since > 0) q.set('since', String(opts.since))
  const token = getToken()
  if (token) q.set('token', token)
  const qs = q.toString()
  const url = `/api/boards/${enc(namespace)}/${enc(id)}/stream${qs ? `?${qs}` : ''}`
  const es = new EventSource(url)
  const handle = (ev: Event) => {
    const me = ev as MessageEvent<string>
    if (!me.data) return
    try {
      const parsed = JSON.parse(me.data) as BoardMessage
      if (parsed && typeof parsed.seq === 'number') {
        onMessage(parsed)
      }
    } catch {
      // Ignore malformed frames; EventSource continues streaming.
    }
  }
  es.addEventListener('message', handle)
  if (opts.onOpen) es.onopen = opts.onOpen
  if (opts.onError) es.onerror = opts.onError
  return () => {
    es.removeEventListener('message', handle)
    es.close()
  }
}

export async function getBoardArtifact(
  namespace: string,
  id: string,
  name: string,
  version?: number,
): Promise<BoardDecryptedArtifact> {
  const qs = version && version > 0 ? `?version=${encodeURIComponent(String(version))}` : ''
  const res = await apiFetch(`/api/boards/${enc(namespace)}/${enc(id)}/artifacts/${enc(name)}${qs}`)
  if (!res.ok) throw await failure(res)
  return res.json()
}

export async function postBoardMessage(
  namespace: string,
  id: string,
  input: PostBoardMessageInput,
): Promise<BoardMessage> {
  const res = await apiFetch(`/api/boards/${enc(namespace)}/${enc(id)}/messages`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(input),
  })
  if (!res.ok) throw await failure(res)
  return res.json()
}

export async function pauseBoard(namespace: string, id: string): Promise<BoardStatusResponse> {
  const res = await apiFetch(`/api/boards/${enc(namespace)}/${enc(id)}/pause`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({}),
  })
  if (!res.ok) throw await failure(res)
  return res.json()
}

export async function resumeBoard(
  namespace: string,
  id: string,
  wakeUnread = false,
): Promise<BoardStatusResponse> {
  const res = await apiFetch(`/api/boards/${enc(namespace)}/${enc(id)}/resume`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ wakeUnread }),
  })
  if (!res.ok) throw await failure(res)
  return res.json()
}

export async function closeBoard(namespace: string, id: string): Promise<BoardStatusResponse> {
  const res = await apiFetch(`/api/boards/${enc(namespace)}/${enc(id)}/close`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({}),
  })
  if (!res.ok) throw await failure(res)
  return res.json()
}
