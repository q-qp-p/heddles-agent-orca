import { beforeEach, describe, expect, it, vi } from 'vitest'
import { act, render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { MemoryRouter, Route, Routes } from 'react-router'
import type { BoardDecryptedArtifact, BoardDetail, BoardMessage, BoardSummary } from '../api/boards'
import { ApiError } from '../api/builder'
import { NamespaceProvider } from '../lib/namespace'

const mockListBoards = vi.fn()
const mockGetBoard = vi.fn()
const mockGetBoardArtifact = vi.fn()
const mockPostBoardMessage = vi.fn()
const mockPauseBoard = vi.fn()
const mockResumeBoard = vi.fn()
const mockCloseBoard = vi.fn()
let streamHandler: ((msg: BoardMessage) => void) | null = null
let streamOnOpen: (() => void) | undefined

vi.mock('../api/boards', () => ({
  listBoards: (...args: unknown[]) => mockListBoards(...args),
  getBoard: (...args: unknown[]) => mockGetBoard(...args),
  getBoardArtifact: (...args: unknown[]) => mockGetBoardArtifact(...args),
  postBoardMessage: (...args: unknown[]) => mockPostBoardMessage(...args),
  pauseBoard: (...args: unknown[]) => mockPauseBoard(...args),
  resumeBoard: (...args: unknown[]) => mockResumeBoard(...args),
  closeBoard: (...args: unknown[]) => mockCloseBoard(...args),
  subscribeBoardStream: (
    _ns: string,
    _id: string,
    onMessage: (msg: BoardMessage) => void,
    opts?: { onOpen?: () => void },
  ) => {
    streamHandler = onMessage
    streamOnOpen = opts?.onOpen
    return () => {
      streamHandler = null
      streamOnOpen = undefined
    }
  },
}))

const mockGetMe = vi.fn()
vi.mock('../api/fleet', () => ({ getMe: () => mockGetMe() }))

import { BoardsView } from './BoardsView'

const boardSummary: BoardSummary = {
  id: 'brd-1',
  tenantId: 'tnt_alpha',
  namespace: 'team-a',
  topic: 'Investigate checkout latency',
  kind: 'task',
  rootRunId: 'run-root-1',
  workflowName: 'wf-incident',
  createdByType: 'agent',
  createdById: 'team-a/alice',
  status: 'open',
  maxWakes: 20,
  wakeCount: 3,
  budgetMaxUsd: 5.0,
  spentUsd: 0.42,
  idleSandboxTtlSec: 900,
  nextSeq: 3,
  memberCount: 2,
  createdAt: '2026-12-07T06:00:00Z',
  updatedAt: '2026-12-07T06:10:00Z',
}

const boardDetail: BoardDetail = {
  board: boardSummary,
  members: [
    { agent: 'team-a/alice', namespace: 'team-a', agentName: 'alice', role: 'read_write', addedBy: 'team-a/alice', lastReadSeq: 2, joinedAt: '2026-12-07T06:00:00Z' },
    { agent: 'team-a/bob', namespace: 'team-a', agentName: 'bob', role: 'read_write', addedBy: 'team-a/alice', lastReadSeq: 1, joinedAt: '2026-12-07T06:00:00Z' },
  ],
  messages: [
    {
      seq: 1,
      msgId: 'msg-1',
      senderType: 'agent',
      senderId: 'team-a/alice',
      senderRunId: 'run-alice-1',
      recipients: ['team-a/alice', 'team-a/bob'],
      isNarrowed: false,
      body: 'Found connection pool saturation on checkout-db.',
      artifacts: [
        { name: 'analysis.md', version: 2, content_type: 'text/markdown', sha384: 'abc123def456', size_bytes: 256 },
      ],
      verified: true,
      signatureAlg: 'ml-dsa-87',
      provenanceLabel: 'Agent team-a/alice (run run-alice-1)',
      createdAt: '2026-12-07T06:01:00Z',
    },
    {
      seq: 2,
      msgId: 'msg-2',
      senderType: 'agent',
      senderId: 'team-a/bob',
      senderRunId: 'run-bob-1',
      recipients: ['team-a/bob'],
      isNarrowed: true,
      body: '',
      verified: false,
      verifyError: 'envelope verification failed: bad signature',
      signatureAlg: 'ml-dsa-87',
      provenanceLabel: 'Unverified Agent team-a/bob (run run-bob-1)',
      createdAt: '2026-12-07T06:02:00Z',
    },
  ],
  artifacts: [
    { name: 'analysis.md', version: 1, contentType: 'text/markdown', sizeBytes: 120, plaintextSha384: 'sha-v1', isNarrowed: false, createdAt: '2026-12-07T06:00:30Z' },
    { name: 'analysis.md', version: 2, contentType: 'text/markdown', sizeBytes: 256, plaintextSha384: 'sha-v2-fingerprint', isNarrowed: false, createdAt: '2026-12-07T06:01:00Z' },
  ],
  wakes: [
    { id: 'wk-1', agent: 'team-a/bob', namespace: 'team-a', agentName: 'bob', triggerMsgId: 'msg-1', runId: 'run-wake-bob', status: 'succeeded', createdAt: '2026-12-07T06:01:05Z' },
  ],
}

const artifactV2: BoardDecryptedArtifact = {
  boardId: 'brd-1',
  name: 'analysis.md',
  version: 2,
  contentType: 'text/markdown',
  sizeBytes: 256,
  plaintextSha384: 'sha-v2-fingerprint',
  isNarrowed: false,
  senderType: 'agent',
  senderId: 'team-a/alice',
  senderRunId: 'run-alice-1',
  content: '# Root Cause\n\nPool max connections was set to 10.',
  encoding: 'utf-8',
  verified: true,
  signatureAlg: 'ml-dsa-87',
  provenanceLabel: 'Agent team-a/alice (run run-alice-1)',
  createdAt: '2026-12-07T06:01:00Z',
}

const artifactV1: BoardDecryptedArtifact = {
  ...artifactV2,
  version: 1,
  plaintextSha384: 'sha-v1',
  content: '# Initial Notes\n\nInvestigating pool metrics.',
}

function renderBoards(initialUrl = '/boards') {
  return render(
    <MemoryRouter initialEntries={[initialUrl]}>
      <NamespaceProvider>
        <Routes>
          <Route path="/boards" element={<BoardsView />} />
          <Route path="/boards/:ns/:id" element={<BoardsView />} />
        </Routes>
      </NamespaceProvider>
    </MemoryRouter>,
  )
}

beforeEach(() => {
  vi.clearAllMocks()
  streamHandler = null
  streamOnOpen = undefined
  mockGetMe.mockResolvedValue({ userId: 'ada', groups: [], tenant: { id: 'tnt_alpha', name: 'alpha' }, workspaces: ['team-a'], roles: ['viewer', 'runner'] })
  mockListBoards.mockResolvedValue([boardSummary])
  mockGetBoard.mockResolvedValue(boardDetail)
  mockGetBoardArtifact.mockImplementation(async (_ns: string, _id: string, _name: string, version?: number) =>
    version === 1 ? artifactV1 : artifactV2,
  )
  mockPostBoardMessage.mockResolvedValue({
    seq: 3,
    msgId: 'msg-human-3',
    senderType: 'human',
    senderId: 'ada',
    recipients: ['team-a/bob'],
    isNarrowed: true,
    body: 'Increase pool size to 50 and verify.',
    verified: true,
    signatureAlg: 'ml-dsa-87',
    provenanceLabel: 'Human ada (via operator gateway)',
    createdAt: '2026-12-07T06:05:00Z',
  } satisfies BoardMessage)
  mockPauseBoard.mockResolvedValue({ boardId: 'brd-1', status: 'paused' })
  mockResumeBoard.mockResolvedValue({ boardId: 'brd-1', status: 'open', woken: 1 })
  mockCloseBoard.mockResolvedValue({ boardId: 'brd-1', status: 'closed' })
})

describe('BoardsView', () => {
  it('lists boards with metadata and filters by status', async () => {
    renderBoards('/boards')
    expect(await screen.findByText('Investigate checkout latency')).toBeInTheDocument()
    expect(screen.getByText('2 members')).toBeInTheDocument()
    expect(screen.getByText('3/20 wakes')).toBeInTheDocument()
    expect(screen.getByText('$0.42')).toBeInTheDocument()

    await userEvent.selectOptions(screen.getByLabelText('Filter by status'), 'paused')
    await waitFor(() => {
      expect(mockListBoards).toHaveBeenLastCalledWith({ namespace: undefined, status: 'paused' })
    })
  })

  it('badges boards that have runs in flight in the list', async () => {
    mockListBoards.mockResolvedValue([
      { ...boardSummary, activeRunCount: 2 },
      { ...boardSummary, id: 'brd-2', topic: 'Idle board', activeRunCount: 0 },
    ])
    renderBoards('/boards')
    expect(await screen.findByText('Investigate checkout latency')).toBeInTheDocument()
    expect(screen.getByText('2 active')).toBeInTheDocument()
    expect(screen.getAllByText(/active$/)).toHaveLength(1)
  })

  it('shows runs in progress on the board, linked to the live run', async () => {
    mockGetBoard.mockResolvedValue({
      ...boardDetail,
      members: [
        boardDetail.members[0],
        { ...boardDetail.members[1], activeWakeRunId: 'run-wake-bob-2' },
      ],
      wakes: [
        { id: 'wk-2', agent: 'team-a/bob', namespace: 'team-a', agentName: 'bob', triggerMsgId: 'msg-2', runId: 'run-wake-bob-2', status: 'running', createdAt: '2026-12-07T06:03:00Z' },
      ],
    } satisfies BoardDetail)
    renderBoards('/boards/team-a/brd-1')
    const strip = await screen.findByTestId('active-runs')
    expect(strip).toHaveTextContent('Active runs:')
    expect(strip).not.toHaveTextContent('No runs in progress')
    const link = strip.querySelector('a')
    expect(link).toHaveTextContent('bob')
    expect(link?.getAttribute('href')).toContain('run-wake-bob-2')
  })

  it('says no runs are in progress when every member is idle', async () => {
    renderBoards('/boards/team-a/brd-1')
    expect(await screen.findByTestId('active-runs')).toHaveTextContent('No runs in progress')
  })

  it('shows verified messages, tamper warning, narrowed pills, wake pills, and receives live SSE updates', async () => {
    renderBoards('/boards/team-a/brd-1')
    expect(await screen.findByText('Found connection pool saturation on checkout-db.')).toBeInTheDocument()
    expect(screen.getByText('Verified (ML-DSA-87)')).toBeInTheDocument()
    expect(screen.getByText('Tamper warning')).toBeInTheDocument()
    expect(screen.getByText(/envelope verification failed: bad signature/)).toBeInTheDocument()
    expect(screen.getByText('All')).toBeInTheDocument()
    expect(screen.getByText('To: team-a/bob')).toBeInTheDocument()
    expect(screen.getByRole('link', { name: 'Wake bob: succeeded' })).toHaveAttribute('href', '/runs/live/team-a/run-wake-bob')

    // Deliver a live SSE human message and verify it appears cleanly.
    act(() => {
      streamOnOpen?.()
      streamHandler?.({
        seq: 3,
        msgId: 'msg-live-3',
        senderType: 'human',
        senderId: 'ada',
        recipients: ['team-a/alice', 'team-a/bob'],
        isNarrowed: false,
        body: 'Live SSE update from human operator.',
        verified: true,
        signatureAlg: 'ml-dsa-87',
        provenanceLabel: 'Human ada (via operator gateway)',
        createdAt: '2026-12-07T06:06:00Z',
      })
    })
    expect(await screen.findByText('Live SSE update from human operator.')).toBeInTheDocument()
    expect(screen.getByText('Live')).toBeInTheDocument()
    expect(screen.getByText('Human')).toBeInTheDocument()
  })

  it('opens the versioned artifacts drawer, verifies SHA-384, and switches versions', async () => {
    renderBoards('/boards/team-a/brd-1')
    await screen.findByText('Found connection pool saturation on checkout-db.')

    await userEvent.click(screen.getByRole('button', { name: /analysis\.md v2/ }))
    expect(await screen.findByText('sha-v2-fingerprint')).toBeInTheDocument()
    expect(screen.getByText('Pool max connections was set to 10.')).toBeInTheDocument()

    await userEvent.selectOptions(screen.getByLabelText('Artifact version'), '1')
    expect(await screen.findByText('sha-v1')).toBeInTheDocument()
    expect(screen.getByText('Investigating pool metrics.')).toBeInTheDocument()
  })

  it('allows runners to post human steering messages with narrowed recipients and pause/close controls', async () => {
    vi.spyOn(window, 'confirm').mockReturnValue(true)
    renderBoards('/boards/team-a/brd-1')
    await screen.findByText('Found connection pool saturation on checkout-db.')

    // Wake recipients defaults to checked.
    const wakeBox = screen.getByRole('checkbox', { name: 'Wake recipients' })
    expect(wakeBox).toBeChecked()

    // Select a specific recipient and submit a steering message.
    await userEvent.click(screen.getByRole('button', { name: 'team-a/bob' }))
    await userEvent.type(screen.getByLabelText('Steering message'), 'Increase pool size to 50 and verify.')
    await userEvent.click(screen.getByRole('button', { name: 'Send' }))

    await waitFor(() => {
      expect(mockPostBoardMessage).toHaveBeenCalledWith('team-a', 'brd-1', {
        body: 'Increase pool size to 50 and verify.',
        to: ['team-a/bob'],
        wake: true,
      })
    })
    expect(await screen.findByText('Increase pool size to 50 and verify.')).toBeInTheDocument()

    // Pause and Close controls call the lifecycle endpoints.
    await userEvent.click(screen.getByRole('button', { name: 'Pause wakes' }))
    expect(mockPauseBoard).toHaveBeenCalledWith('team-a', 'brd-1')

    await userEvent.click(screen.getByRole('button', { name: 'Close board' }))
    expect(mockCloseBoard).toHaveBeenCalledWith('team-a', 'brd-1')
  })

  it('hides composer and lifecycle actions for viewer-only users while preserving audit decryption', async () => {
    mockGetMe.mockResolvedValue({ userId: 'vic', groups: [], tenant: { id: 'tnt_alpha', name: 'alpha' }, workspaces: ['team-a'], roles: ['viewer'] })
    renderBoards('/boards/team-a/brd-1')

    expect(await screen.findByText('Found connection pool saturation on checkout-db.')).toBeInTheDocument()
    expect(await screen.findByText(/Read-only audit view/)).toBeInTheDocument()
    expect(screen.queryByLabelText('Steering message')).not.toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Pause wakes' })).not.toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Close board' })).not.toBeInTheDocument()
  })

  it('hides composer on closed boards and handles 503 unavailability cleanly', async () => {
    mockGetBoard.mockResolvedValue({ ...boardDetail, board: { ...boardSummary, status: 'closed' } })
    renderBoards('/boards/team-a/brd-1')
    expect(await screen.findByText(/This board is closed/)).toBeInTheDocument()
    expect(screen.queryByLabelText('Steering message')).not.toBeInTheDocument()

    mockListBoards.mockRejectedValue(new ApiError(503, 'agent boards unavailable'))
    renderBoards('/boards')
    expect(await screen.findByText(/require PostgreSQL and a configured connection keyring/)).toBeInTheDocument()
  })
})
