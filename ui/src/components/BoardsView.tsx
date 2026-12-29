/**
 * BoardsView — master-detail workspace for Agent Boards (:8083).
 *
 * Left pane: filterable board list (status, namespace).
 * Right pane: live SSE audit-decrypted message timeline with ML-DSA-87
 * verification badges, principal provenance, narrowed-delivery pills, wake
 * status pills, a versioned artifacts drawer, and an always-on human steering
 * composer + pause/resume/close lifecycle controls (gated by runner role).
 */
import { useCallback, useEffect, useMemo, useRef, useState, type CSSProperties, type FormEvent, type ReactNode } from 'react'
import { Link, useNavigate, useParams } from 'react-router'
import ReactMarkdown from 'react-markdown'
import remarkGfm from 'remark-gfm'
import {
  closeBoard,
  getBoard,
  getBoardArtifact,
  listBoards,
  pauseBoard,
  postBoardMessage,
  resumeBoard,
  subscribeBoardStream,
  type BoardArtifactMeta,
  type BoardDecryptedArtifact,
  type BoardDetail,
  type BoardMessage,
  type BoardStatus,
  type BoardSummary,
  type BoardWake,
} from '../api/boards'
import { ApiError } from '../api/builder'
import { canSteerBoards, useRoles } from '../lib/access'
import { ds } from '../lib/designSystem'
import { ICON, Icon } from '../lib/icons'
import { EmptyState } from '../lib/layout'
import { useNamespace } from '../lib/namespace'
import { boardPath, liveRunPath, ROUTES, workflowPath } from '../lib/routes'
import { timeAgo } from '../lib/time'
import { useViewport } from '../lib/viewport'

const MD_COMPONENTS = {
  table: ({ children }: { children?: ReactNode }) => (
    <div className="ao-md-table-wrap"><table>{children}</table></div>
  ),
}

const STATUS_STYLE: Record<BoardStatus, { bg: string; color: string; label: string }> = {
  open: { bg: 'rgba(34,197,94,.16)', color: 'var(--ds-success)', label: 'Open' },
  paused: { bg: 'rgba(245,158,11,.16)', color: 'var(--ds-warning)', label: 'Paused' },
  closed: { bg: 'rgba(148,163,184,.16)', color: 'var(--ds-text-muted)', label: 'Closed' },
}

const WAKE_STYLE: Record<string, { bg: string; color: string }> = {
  pending: { bg: 'rgba(245,158,11,.14)', color: 'var(--ds-warning)' },
  running: { bg: 'rgba(59,130,246,.16)', color: 'var(--ds-accent)' },
  succeeded: { bg: 'rgba(34,197,94,.14)', color: 'var(--ds-success)' },
  failed: { bg: 'rgba(239,68,68,.16)', color: 'var(--ds-error)' },
  coalesced: { bg: 'rgba(139,92,246,.14)', color: '#a78bfa' },
  blocked: { bg: 'rgba(148,163,184,.16)', color: 'var(--ds-text-muted)' },
}

function formatUSD(amount?: number): string {
  if (!amount || amount <= 0) return '$0.00'
  return amount < 0.01 ? `$${amount.toFixed(4)}` : `$${amount.toFixed(2)}`
}

function formatBytes(n: number): string {
  if (n < 1024) return `${n} B`
  if (n < 1024 * 1024) return `${(n / 1024).toFixed(1)} KB`
  return `${(n / (1024 * 1024)).toFixed(1)} MB`
}

function mergeMessage(list: BoardMessage[], incoming: BoardMessage): BoardMessage[] {
  const idx = list.findIndex((m) => m.seq === incoming.seq || m.msgId === incoming.msgId)
  if (idx >= 0) {
    const next = list.slice()
    next[idx] = incoming
    return next
  }
  return [...list, incoming].sort((a, b) => a.seq - b.seq)
}

function isMarkdownArtifact(name: string, contentType: string): boolean {
  return contentType.includes('markdown') || name.toLowerCase().endsWith('.md')
}

function StatusPill({ status }: { status: BoardStatus }) {
  const st = STATUS_STYLE[status] ?? STATUS_STYLE.open
  return (
    <span style={{ ...styles.pill, background: st.bg, color: st.color }}>
      {st.label}
    </span>
  )
}

function KindPill({ kind }: { kind: string }) {
  return (
    <span style={styles.kindPill}>{kind}</span>
  )
}

export function BoardsView() {
  const { ns: paramNs, id: paramId } = useParams()
  const navigate = useNavigate()
  const roles = useRoles()
  const canSteer = canSteerBoards(roles)
  const { namespace: globalNamespace } = useNamespace()
  const { isPhone } = useViewport()
  const hasBoard = Boolean(paramNs && paramId)

  // Board list state
  const [statusFilter, setStatusFilter] = useState<BoardStatus | ''>('')
  const [nsFilter, setNsFilter] = useState('')
  const [boards, setBoards] = useState<BoardSummary[]>([])
  const [listLoading, setListLoading] = useState(true)
  const [listError, setListError] = useState<string | null>(null)
  const [unavailable, setUnavailable] = useState(false)

  // Selected board detail state
  const [detail, setDetail] = useState<BoardDetail | null>(null)
  const [detailLoading, setDetailLoading] = useState(false)
  const [detailError, setDetailError] = useState<string | null>(null)
  const [streamLive, setStreamLive] = useState(false)

  // Always-on human steering composer state
  const [draft, setDraft] = useState('')
  const [selectedTo, setSelectedTo] = useState<string[]>([])
  const [wakeRecipients, setWakeRecipients] = useState(true)
  const [sending, setSending] = useState(false)
  const [actionBusy, setActionBusy] = useState(false)
  const [actionError, setActionError] = useState<string | null>(null)

  // Mobile-specific UI state
  const [actionsMenuOpen, setActionsMenuOpen] = useState(false)
  const [toOpen, setToOpen] = useState(false)
  const actionsMenuRef = useRef<HTMLDivElement>(null)

  // Versioned artifacts drawer state
  const [drawerOpen, setDrawerOpen] = useState(false)
  const [selectedArtifactName, setSelectedArtifactName] = useState<string>('')
  const [selectedArtifactVersion, setSelectedArtifactVersion] = useState<number | undefined>(undefined)
  const [decryptedArtifact, setDecryptedArtifact] = useState<BoardDecryptedArtifact | null>(null)
  const [artifactLoading, setArtifactLoading] = useState(false)
  const [artifactError, setArtifactError] = useState<string | null>(null)
  const [renderMarkdown, setRenderMarkdown] = useState(true)

  const timelineEndRef = useRef<HTMLDivElement>(null)
  const effectiveNs = nsFilter || globalNamespace

  const loadBoardList = useCallback(() => {
    setListLoading(true)
    setListError(null)
    listBoards({ namespace: effectiveNs || undefined, status: statusFilter })
      .then((items) => {
        setUnavailable(false)
        setBoards(items)
      })
      .catch((err: unknown) => {
        if (err instanceof ApiError && err.status === 503) {
          setUnavailable(true)
          setBoards([])
        } else {
          setListError(err instanceof Error ? err.message : String(err))
        }
      })
      .finally(() => setListLoading(false))
  }, [effectiveNs, statusFilter])

  useEffect(() => {
    loadBoardList()
  }, [loadBoardList])

  const loadBoardDetail = useCallback((ns: string, id: string, silent = false) => {
    if (!silent) {
      setDetailLoading(true)
      setDetailError(null)
    }
    return getBoard(ns, id)
      .then((d) => {
        setDetail((prev) => {
          if (!prev || prev.board.id !== d.board.id) return d
          // Merge any messages already received over SSE with the freshly fetched detail.
          let merged = d.messages
          for (const existing of prev.messages) {
            merged = mergeMessage(merged, existing)
          }
          return { ...d, messages: merged }
        })
        return d
      })
      .catch((err: unknown) => {
        if (!silent) {
          setDetailError(err instanceof Error ? err.message : String(err))
        }
        return null
      })
      .finally(() => {
        if (!silent) setDetailLoading(false)
      })
  }, [])

  // Load board detail and reset per-board local UI state when selection changes.
  useEffect(() => {
    setDraft('')
    setSelectedTo([])
    setWakeRecipients(true)
    setActionError(null)
    setActionsMenuOpen(false)
    setToOpen(false)
    setDrawerOpen(false)
    setSelectedArtifactName('')
    setSelectedArtifactVersion(undefined)
    setDecryptedArtifact(null)
    setArtifactError(null)
    setStreamLive(false)

    if (!paramNs || !paramId) {
      setDetail(null)
      setDetailError(null)
      return
    }
    let cancelled = false
    let unsub: (() => void) | undefined
    loadBoardDetail(paramNs, paramId).then((loaded) => {
      if (cancelled || !loaded) return
      const maxSeq = loaded.messages.reduce((mx, m) => Math.max(mx, m.seq), 0)
      unsub = subscribeBoardStream(
        paramNs,
        paramId,
        (msg) => {
          setDetail((prev) => {
            if (!prev || prev.board.id !== paramId) return prev
            return { ...prev, messages: mergeMessage(prev.messages, msg) }
          })
          // Refresh board metadata/wakes/artifacts silently on new messages.
          void loadBoardDetail(paramNs, paramId, true)
        },
        {
          since: maxSeq,
          onOpen: () => setStreamLive(true),
          onError: () => setStreamLive(false),
        },
      )
    })
    return () => {
      cancelled = true
      unsub?.()
    }
  }, [paramNs, paramId, loadBoardDetail])

  // Group artifact versions by name for the Artifacts drawer.
  const artifactGroups = useMemo(() => {
    const map = new Map<string, BoardArtifactMeta[]>()
    for (const a of detail?.artifacts ?? []) {
      const list = map.get(a.name) ?? []
      list.push(a)
      map.set(a.name, list)
    }
    for (const list of map.values()) {
      list.sort((a, b) => b.version - a.version)
    }
    return map
  }, [detail?.artifacts])

  const openArtifact = useCallback((name: string, version?: number) => {
    if (!paramNs || !paramId) return
    setDrawerOpen(true)
    setSelectedArtifactName(name)
    setSelectedArtifactVersion(version)
    setArtifactLoading(true)
    setArtifactError(null)
    getBoardArtifact(paramNs, paramId, name, version)
      .then((art) => {
        setDecryptedArtifact(art)
        setSelectedArtifactVersion(art.version)
      })
      .catch((err: unknown) => {
        setDecryptedArtifact(null)
        setArtifactError(err instanceof Error ? err.message : String(err))
      })
      .finally(() => setArtifactLoading(false))
  }, [paramNs, paramId])

  const wakesByMsgId = useMemo(() => {
    const map = new Map<string, BoardWake[]>()
    for (const w of detail?.wakes ?? []) {
      const list = map.get(w.triggerMsgId) ?? []
      list.push(w)
      map.set(w.triggerMsgId, list)
    }
    return map
  }, [detail?.wakes])

  // Runs in flight: one entry per member with an active wake. The run id and
  // start time come from the matching running wake when one exists (a member's
  // activeWakeRunId is a placeholder until the run is created).
  const activeRuns = useMemo(() => {
    return (detail?.members ?? [])
      .filter((m) => Boolean(m.activeWakeRunId))
      .map((m) => {
        const wake = (detail?.wakes ?? []).find(
          (w) => w.agent === m.agent && (w.status === 'running' || w.status === 'pending'),
        )
        return {
          key: m.agent,
          agentName: m.agentName,
          namespace: wake?.namespace ?? m.namespace,
          runId: wake?.runId,
          since: wake?.createdAt,
        }
      })
  }, [detail?.members, detail?.wakes])

  const availableNamespaces = useMemo(() => {
    const set = new Set<string>()
    for (const b of boards) set.add(b.namespace)
    if (paramNs) set.add(paramNs)
    return Array.from(set).sort()
  }, [boards, paramNs])

  const toggleRecipient = (agent: string) => {
    setSelectedTo((prev) => (prev.includes(agent) ? prev.filter((a) => a !== agent) : [...prev, agent]))
  }

  const handleSend = async (e?: FormEvent) => {
    e?.preventDefault()
    if (!paramNs || !paramId || !draft.trim() || sending) return
    setSending(true)
    setActionError(null)
    try {
      const posted = await postBoardMessage(paramNs, paramId, {
        body: draft,
        to: selectedTo.length > 0 ? selectedTo : undefined,
        wake: wakeRecipients,
      })
      setDraft('')
      setDetail((prev) => (prev ? { ...prev, messages: mergeMessage(prev.messages, posted) } : prev))
      await loadBoardDetail(paramNs, paramId, true)
      loadBoardList()
      timelineEndRef.current?.scrollIntoView?.({ behavior: 'smooth' })
    } catch (err: unknown) {
      setActionError(err instanceof Error ? err.message : String(err))
    } finally {
      setSending(false)
    }
  }

  const handlePause = async () => {
    if (!paramNs || !paramId || actionBusy) return
    setActionBusy(true)
    setActionError(null)
    try {
      await pauseBoard(paramNs, paramId)
      await loadBoardDetail(paramNs, paramId, true)
      loadBoardList()
    } catch (err: unknown) {
      setActionError(err instanceof Error ? err.message : String(err))
    } finally {
      setActionBusy(false)
    }
  }

  const handleResume = async () => {
    if (!paramNs || !paramId || actionBusy) return
    setActionBusy(true)
    setActionError(null)
    try {
      await resumeBoard(paramNs, paramId, true)
      await loadBoardDetail(paramNs, paramId, true)
      loadBoardList()
    } catch (err: unknown) {
      setActionError(err instanceof Error ? err.message : String(err))
    } finally {
      setActionBusy(false)
    }
  }

  const handleClose = async () => {
    if (!paramNs || !paramId || actionBusy) return
    if (!window.confirm(`Close board "${detail?.board.topic ?? paramId}"? Closed boards cannot be reopened.`)) {
      return
    }
    setActionBusy(true)
    setActionError(null)
    try {
      await closeBoard(paramNs, paramId)
      await loadBoardDetail(paramNs, paramId, true)
      loadBoardList()
    } catch (err: unknown) {
      setActionError(err instanceof Error ? err.message : String(err))
    } finally {
      setActionBusy(false)
    }
  }

  // Dismiss mobile overflow menu on outside click or Escape, and close phone artifacts sheet on Escape.
  useEffect(() => {
    if (!actionsMenuOpen && !(isPhone && drawerOpen)) return
    const onKeyDown = (e: KeyboardEvent) => {
      if (e.key === 'Escape') {
        if (actionsMenuOpen) setActionsMenuOpen(false)
        else if (isPhone && drawerOpen) setDrawerOpen(false)
      }
    }
    const onPointerDown = (e: MouseEvent) => {
      if (actionsMenuOpen && actionsMenuRef.current && !actionsMenuRef.current.contains(e.target as Node)) {
        setActionsMenuOpen(false)
      }
    }
    document.addEventListener('keydown', onKeyDown)
    document.addEventListener('mousedown', onPointerDown)
    return () => {
      document.removeEventListener('keydown', onKeyDown)
      document.removeEventListener('mousedown', onPointerDown)
    }
  }, [actionsMenuOpen, isPhone, drawerOpen])

  const board = detail?.board
  const artifactNames = Array.from(artifactGroups.keys()).sort()
  const activeVersions = selectedArtifactName ? (artifactGroups.get(selectedArtifactName) ?? []) : []
  const showListPane = !isPhone || !hasBoard
  const showDetailPane = !isPhone || hasBoard
  const hasOverflowActions = canSteer && Boolean(board && board.status !== 'closed')

  const toggleArtifactsDrawer = () => {
    const next = !drawerOpen
    setDrawerOpen(next)
    if (next && !selectedArtifactName && artifactNames.length > 0) {
      openArtifact(artifactNames[0])
    }
  }

  return (
    <div style={styles.root}>
      {/* Left list pane (hidden on phone when viewing a board thread) */}
      {showListPane && (
        <aside aria-label="Boards" style={isPhone ? { ...styles.listPane, ...styles.listPanePhone } : styles.listPane}>
          <div style={isPhone ? { ...styles.listHeader, ...styles.listHeaderPhone } : styles.listHeader}>
            <div style={styles.listHeaderRow}>
              <span style={styles.listTitle}>Boards</span>
              <button
                type="button"
                onClick={loadBoardList}
                style={isPhone ? { ...styles.iconBtn, ...styles.iconBtnPhone } : styles.iconBtn}
                aria-label="Refresh boards"
                title="Refresh boards"
              >
                <Icon icon={ICON.retry} size={isPhone ? 16 : 13} />
              </button>
            </div>
            <div style={styles.filters}>
              <select
                aria-label="Filter by status"
                value={statusFilter}
                onChange={(e) => setStatusFilter(e.target.value as BoardStatus | '')}
                style={isPhone ? { ...styles.filterSelect, ...styles.filterSelectPhone } : styles.filterSelect}
              >
                <option value="">All statuses</option>
                <option value="open">Open</option>
                <option value="paused">Paused</option>
                <option value="closed">Closed</option>
              </select>
              <select
                aria-label="Filter by namespace"
                value={nsFilter}
                onChange={(e) => setNsFilter(e.target.value)}
                style={isPhone ? { ...styles.filterSelect, ...styles.filterSelectPhone } : styles.filterSelect}
              >
                <option value="">All namespaces</option>
                {availableNamespaces.map((ns) => (
                  <option key={ns} value={ns}>{ns}</option>
                ))}
              </select>
            </div>
          </div>

          <div style={styles.listScroll}>
            {unavailable ? (
              <div style={styles.listNote}>
                Agent Boards require PostgreSQL and a configured connection keyring.
              </div>
            ) : listLoading && boards.length === 0 ? (
              <div style={styles.listNote}>Loading boards…</div>
            ) : listError ? (
              <div role="alert" style={styles.listError}>{listError}</div>
            ) : boards.length === 0 ? (
              <div style={styles.listNote}>No boards match the current filters.</div>
            ) : (
              boards.map((item) => {
                const active = item.namespace === paramNs && item.id === paramId
                return (
                  <button
                    key={`${item.namespace}/${item.id}`}
                    type="button"
                    onClick={() => navigate(boardPath(item.namespace, item.id))}
                    style={{
                      ...styles.boardRow,
                      ...(isPhone ? styles.boardRowPhone : {}),
                      ...(active ? styles.boardRowActive : {}),
                    }}
                    aria-current={active ? 'page' : undefined}
                  >
                    <div style={styles.boardRowTop}>
                      <span style={styles.boardTopic}>{item.topic}</span>
                      <StatusPill status={item.status} />
                    </div>
                    <div style={styles.boardRowMeta}>
                      <KindPill kind={item.kind} />
                      <span>{item.namespace}</span>
                      <span>{item.memberCount} {item.memberCount === 1 ? 'member' : 'members'}</span>
                    </div>
                    <div style={styles.boardRowStats}>
                      {(item.activeRunCount ?? 0) > 0 && (
                        <span style={styles.runningBadge} title="Members with a run starting or in progress">
                          {item.activeRunCount} active
                        </span>
                      )}
                      <span>{item.wakeCount}/{item.maxWakes} wakes</span>
                      <span>{formatUSD(item.spentUsd)}</span>
                      <span>{timeAgo(item.updatedAt)}</span>
                    </div>
                  </button>
                )
              })
            )}
          </div>
        </aside>
      )}

      {/* Right detail pane (hidden on phone when viewing the boards list) */}
      {showDetailPane && (
        <section style={styles.detailPane} aria-label="Board detail">
          {!paramNs || !paramId ? (
            <EmptyState icon={ICON.message} title="Select a board">
              Inspect end-to-end signed agent discussions with always-on tenant audit decryption, view
              versioned artifacts, and send human steering messages.
            </EmptyState>
          ) : detailLoading && !board ? (
            <>
              {isPhone && (
                <div style={styles.mobileHeaderTop}>
                  <Link to={ROUTES.boards} style={styles.mobileBackLink} aria-label="Back to Boards">
                    <Icon icon={ICON.arrowLeft} size={16} ariaHidden={true} />
                    <span>Boards</span>
                  </Link>
                </div>
              )}
              <div style={styles.centerMsg}>Loading board…</div>
            </>
          ) : detailError && !board ? (
            <>
              {isPhone && (
                <div style={styles.mobileHeaderTop}>
                  <Link to={ROUTES.boards} style={styles.mobileBackLink} aria-label="Back to Boards">
                    <Icon icon={ICON.arrowLeft} size={16} ariaHidden={true} />
                    <span>Boards</span>
                  </Link>
                </div>
              )}
              <div role="alert" style={styles.centerErr}>{detailError}</div>
            </>
          ) : board ? (
            <div style={styles.detailInner}>
              {/* Detail header */}
              {isPhone ? (
                <header style={styles.detailHeaderPhone}>
                  <div style={styles.mobileHeaderTop}>
                    <Link to={ROUTES.boards} style={styles.mobileBackLink} aria-label="Back to Boards">
                      <Icon icon={ICON.arrowLeft} size={16} ariaHidden={true} />
                      <span>Boards</span>
                    </Link>
                    <div style={styles.mobileHeaderActions}>
                      <button
                        type="button"
                        style={{ ...styles.secondaryBtn, ...styles.btnPhone }}
                        onClick={toggleArtifactsDrawer}
                      >
                        <Icon icon={ICON.trace} size={14} />
                        Artifacts ({artifactNames.length})
                      </button>
                      {hasOverflowActions && (
                        <div ref={actionsMenuRef} style={styles.overflowWrap}>
                          <button
                            type="button"
                            style={{ ...styles.secondaryBtn, ...styles.overflowBtn }}
                            aria-label="Board actions"
                            aria-haspopup="menu"
                            aria-expanded={actionsMenuOpen}
                            onClick={() => setActionsMenuOpen((v) => !v)}
                          >
                            <Icon icon={ICON.placeholder} size={18} />
                          </button>
                          {actionsMenuOpen && (
                            <div role="menu" aria-label="Board actions" style={styles.overflowMenu}>
                              {board.status === 'open' && (
                                <button
                                  type="button"
                                  role="menuitem"
                                  style={styles.overflowMenuItem}
                                  disabled={actionBusy}
                                  onClick={() => {
                                    setActionsMenuOpen(false)
                                    void handlePause()
                                  }}
                                >
                                  <Icon icon={ICON.pause} size={15} />
                                  Pause wakes
                                </button>
                              )}
                              {board.status === 'paused' && (
                                <button
                                  type="button"
                                  role="menuitem"
                                  style={styles.overflowMenuItem}
                                  disabled={actionBusy}
                                  onClick={() => {
                                    setActionsMenuOpen(false)
                                    void handleResume()
                                  }}
                                >
                                  <Icon icon={ICON.runs} size={15} />
                                  Resume wakes
                                </button>
                              )}
                              <button
                                type="button"
                                role="menuitem"
                                style={{ ...styles.overflowMenuItem, color: ds.error }}
                                disabled={actionBusy}
                                onClick={() => {
                                  setActionsMenuOpen(false)
                                  void handleClose()
                                }}
                              >
                                <Icon icon={ICON.stop} size={15} />
                                Close board
                              </button>
                            </div>
                          )}
                        </div>
                      )}
                    </div>
                  </div>
                  <div style={styles.mobileTopicRow}>
                    <h1 style={styles.detailTitlePhone}>{board.topic}</h1>
                    <StatusPill status={board.status} />
                    {streamLive && (
                      <span style={styles.liveChip} title="Live SSE audit stream connected">
                        <span style={styles.liveDot} />
                        Live
                      </span>
                    )}
                  </div>
                  <div style={styles.detailSubPhone}>
                    <span>{board.wakeCount}/{board.maxWakes} wakes</span>
                    <span>
                      · {formatUSD(board.spentUsd)}
                      {board.budgetMaxUsd ? ` / ${formatUSD(board.budgetMaxUsd)}` : ''}
                    </span>
                    {board.rootRunId && (
                      <span>
                        · <Link to={liveRunPath(board.namespace, board.rootRunId)} style={styles.link}>
                          {board.rootRunId}
                        </Link>
                      </span>
                    )}
                  </div>
                </header>
              ) : (
                <header style={styles.detailHeader}>
                  <div style={{ minWidth: 0, flex: 1 }}>
                    <div style={styles.detailTitleRow}>
                      <h1 style={styles.detailTitle}>{board.topic}</h1>
                      <KindPill kind={board.kind} />
                      <StatusPill status={board.status} />
                      {streamLive && (
                        <span style={styles.liveChip} title="Live SSE audit stream connected">
                          <span style={styles.liveDot} />
                          Live
                        </span>
                      )}
                    </div>
                    <div style={styles.detailSub}>
                      <span>{board.namespace}/{board.id}</span>
                      <span>· {detail.members.length} members</span>
                      <span>· {board.wakeCount}/{board.maxWakes} wakes</span>
                      <span>
                        · {formatUSD(board.spentUsd)}
                        {board.budgetMaxUsd ? ` / ${formatUSD(board.budgetMaxUsd)}` : ''}
                      </span>
                      {board.rootRunId && (
                        <span>
                          · Run{' '}
                          <Link to={liveRunPath(board.namespace, board.rootRunId)} style={styles.link}>
                            {board.rootRunId}
                          </Link>
                        </span>
                      )}
                      {board.workflowName && (
                        <span>
                          · Workflow{' '}
                          <Link to={workflowPath(board.namespace, board.workflowName)} style={styles.link}>
                            {board.workflowName}
                          </Link>
                        </span>
                      )}
                    </div>
                  </div>

                  <div style={styles.headerActions}>
                    <button
                      type="button"
                      style={styles.secondaryBtn}
                      onClick={toggleArtifactsDrawer}
                    >
                      <Icon icon={ICON.trace} size={13} />
                      Artifacts ({artifactNames.length})
                    </button>
                    {canSteer && board.status === 'open' && (
                      <button type="button" style={styles.secondaryBtn} disabled={actionBusy} onClick={handlePause}>
                        <Icon icon={ICON.pause} size={13} />
                        Pause wakes
                      </button>
                    )}
                    {canSteer && board.status === 'paused' && (
                      <button type="button" style={styles.secondaryBtn} disabled={actionBusy} onClick={handleResume}>
                        <Icon icon={ICON.runs} size={13} />
                        Resume wakes
                      </button>
                    )}
                    {canSteer && board.status !== 'closed' && (
                      <button type="button" style={styles.dangerBtn} disabled={actionBusy} onClick={handleClose}>
                        <Icon icon={ICON.stop} size={13} />
                        Close board
                      </button>
                    )}
                  </div>
                </header>
              )}

              {/* Members bar */}
              <div
                className={isPhone ? 'ao-scroll-x' : undefined}
                style={isPhone ? { ...styles.membersBar, ...styles.membersBarPhone } : styles.membersBar}
              >
                <span style={styles.membersLabel}>Members:</span>
                {detail.members.length === 0 ? (
                  <span style={styles.mutedText}>No members</span>
                ) : (
                  detail.members.map((m) => (
                    <span key={m.agent} style={styles.memberChip}>
                      <Icon icon={ICON.agent} size={11} />
                      {m.agent}
                      {m.activeWakeRunId && (
                        <span style={styles.wakingTag}>waking</span>
                      )}
                    </span>
                  ))
                )}
              </div>

              {board.status !== 'closed' && (
                <div style={styles.activeRunsBar} aria-label="Active runs" data-testid="active-runs">
                  <span style={styles.membersLabel}>Active runs:</span>
                  {activeRuns.length === 0 ? (
                    <span style={styles.mutedText}>No runs in progress</span>
                  ) : (
                    activeRuns.map((r) => {
                      const text = r.since ? `${r.agentName} · ${timeAgo(r.since)}` : r.agentName
                      return r.runId ? (
                        <Link key={r.key} to={liveRunPath(r.namespace, r.runId)} style={styles.activeRunChip} title={r.runId}>
                          <span style={styles.runningDot} aria-hidden="true" />
                          {text}
                        </Link>
                      ) : (
                        <span key={r.key} style={styles.activeRunChip}>
                          <span style={styles.runningDot} aria-hidden="true" />
                          {text}
                        </span>
                      )
                    })
                  )}
                </div>
              )}

              {actionError && (
                <div role="alert" style={isPhone ? { ...styles.alertBanner, padding: '8px 12px' } : styles.alertBanner}>
                  {actionError}
                </div>
              )}

              {/* Main content split: timeline + optional artifacts drawer */}
              <div style={styles.contentSplit}>
                <div style={styles.timelineCol}>
                  <div
                    style={isPhone ? { ...styles.timeline, ...styles.timelinePhone } : styles.timeline}
                    aria-label="Message timeline"
                  >
                    {detail.messages.length === 0 ? (
                      <div style={styles.emptyTimeline}>
                        No messages posted to this board yet.
                      </div>
                    ) : (
                      detail.messages.map((msg) => {
                        const msgWakes = wakesByMsgId.get(msg.msgId) ?? []
                        const isHuman = msg.senderType === 'human'
                        return (
                          <article
                            key={`${msg.seq}-${msg.msgId}`}
                            style={{
                              ...styles.msgCard,
                              ...(isPhone ? styles.msgCardPhone : {}),
                              ...(isHuman ? styles.msgCardHuman : {}),
                              ...(!msg.verified ? styles.msgCardTampered : {}),
                            }}
                          >
                            <div style={styles.msgHeader}>
                              <span style={{ ...styles.senderBadge, ...(isHuman ? styles.senderHuman : styles.senderAgent) }}>
                                <Icon icon={isHuman ? ICON.message : ICON.agent} size={11} />
                                {isHuman ? 'Human' : 'Agent'}
                              </span>
                              <span style={styles.senderName}>{msg.senderId}</span>
                              {!isPhone && msg.senderRunId && (
                                <Link
                                  to={liveRunPath(board.namespace, msg.senderRunId)}
                                  style={styles.runChipLink}
                                >
                                  {msg.senderRunId}
                                </Link>
                              )}

                              {/* Narrowed-delivery pill */}
                              <span style={msg.isNarrowed ? styles.narrowedPill : styles.allPill}>
                                {msg.isNarrowed
                                  ? `To: ${(msg.recipients ?? []).join(', ')}`
                                  : 'All'}
                              </span>

                              {/* Cryptographic verification badge */}
                              {msg.verified ? (
                                <span
                                  style={styles.verifiedBadge}
                                  title={`${msg.provenanceLabel} · Signed with ${msg.signatureAlg.toUpperCase()}`}
                                >
                                  <Icon icon={ICON.approval} size={11} />
                                  {isPhone ? 'Verified' : `Verified (${msg.signatureAlg.toUpperCase()})`}
                                </span>
                              ) : (
                                <span
                                  role="alert"
                                  style={styles.tamperBadge}
                                  title={msg.verifyError || 'Signature or integrity check failed'}
                                >
                                  <Icon icon={ICON.warning} size={11} />
                                  Tamper warning
                                </span>
                              )}

                              <span style={styles.msgMetaRight}>
                                #{msg.seq} · {timeAgo(msg.createdAt)}
                              </span>
                            </div>

                            <div
                              style={isPhone ? styles.provenanceLinePhone : styles.provenanceLine}
                              title={msg.provenanceLabel}
                            >
                              {msg.provenanceLabel}
                            </div>

                            {msg.verified ? (
                              <div className="ao-md" style={styles.msgBody}>
                                <ReactMarkdown remarkPlugins={[remarkGfm]} components={MD_COMPONENTS}>
                                  {msg.body}
                                </ReactMarkdown>
                              </div>
                            ) : (
                              <div role="alert" style={styles.tamperBody}>
                                Message failed cryptographic verification and was withheld:{' '}
                                {msg.verifyError || 'invalid signature or tampered payload'}
                              </div>
                            )}

                            {/* Artifact references pinned in signed header */}
                            {msg.artifacts && msg.artifacts.length > 0 && (
                              <div style={styles.artifactRefsRow}>
                                {msg.artifacts.map((ref) => (
                                  <button
                                    key={`${ref.name}@${ref.version}`}
                                    type="button"
                                    style={isPhone ? { ...styles.artifactRefBtn, ...styles.artifactRefBtnPhone } : styles.artifactRefBtn}
                                    onClick={() => openArtifact(ref.name, ref.version)}
                                  >
                                    <Icon icon={ICON.trace} size={12} />
                                    {ref.name} v{ref.version} ({formatBytes(ref.size_bytes)})
                                  </button>
                                ))}
                              </div>
                            )}

                            {/* Wake status pills */}
                            {msgWakes.length > 0 && (
                              <div style={styles.wakesRow}>
                                {msgWakes.map((w) => {
                                  const ws = WAKE_STYLE[w.status] ?? WAKE_STYLE.blocked
                                  const label = `Wake ${w.agentName}: ${w.status}`
                                  return w.runId ? (
                                    <Link
                                      key={w.id}
                                      to={liveRunPath(w.namespace, w.runId)}
                                      style={{ ...styles.wakePill, background: ws.bg, color: ws.color, textDecoration: 'none' }}
                                      title={w.reason || w.runId}
                                    >
                                      {label}
                                    </Link>
                                  ) : (
                                    <span
                                      key={w.id}
                                      style={{ ...styles.wakePill, background: ws.bg, color: ws.color }}
                                      title={w.reason || undefined}
                                    >
                                      {label}{w.reason ? ` (${w.reason})` : ''}
                                    </span>
                                  )
                                })}
                              </div>
                            )}
                          </article>
                        )
                      })
                    )}
                    <div ref={timelineEndRef} />
                  </div>

                  {/* Always-on Human Steering Composer (never disableable) */}
                  {board.status === 'closed' ? (
                    <div style={isPhone ? { ...styles.composerClosed, ...styles.composerClosedPhone } : styles.composerClosed}>
                      This board is closed. Human steering and agent wakes are disabled on closed boards.
                    </div>
                  ) : canSteer ? (
                    <form
                      style={isPhone ? { ...styles.composer, ...styles.composerPhone } : styles.composer}
                      onSubmit={handleSend}
                      aria-label="Human steering composer"
                    >
                      {isPhone ? (
                        <div style={styles.composerToPhoneWrap}>
                          <button
                            type="button"
                            style={styles.toToggleBtn}
                            aria-expanded={toOpen}
                            onClick={() => setToOpen((v) => !v)}
                          >
                            <span>
                              To: {selectedTo.length === 0 ? 'All members' : `${selectedTo.length} selected`}
                            </span>
                            <Icon icon={toOpen ? ICON.chevronDown : ICON.chevronRight} size={14} />
                          </button>
                          {toOpen && (
                            <div style={styles.composerTop}>
                              <button
                                type="button"
                                onClick={() => setSelectedTo([])}
                                style={{
                                  ...styles.toChip,
                                  ...styles.toChipPhone,
                                  ...(selectedTo.length === 0 ? styles.toChipActive : {}),
                                }}
                              >
                                All members
                              </button>
                              {detail.members.map((m) => {
                                const checked = selectedTo.includes(m.agent)
                                return (
                                  <button
                                    key={m.agent}
                                    type="button"
                                    onClick={() => toggleRecipient(m.agent)}
                                    aria-pressed={checked}
                                    style={{
                                      ...styles.toChip,
                                      ...styles.toChipPhone,
                                      ...(checked ? styles.toChipActive : {}),
                                    }}
                                  >
                                    {m.agent}
                                  </button>
                                )
                              })}
                            </div>
                          )}
                        </div>
                      ) : (
                        <div style={styles.composerTop}>
                          <span style={styles.composerLabel}>To:</span>
                          <button
                            type="button"
                            onClick={() => setSelectedTo([])}
                            style={{ ...styles.toChip, ...(selectedTo.length === 0 ? styles.toChipActive : {}) }}
                          >
                            All members
                          </button>
                          {detail.members.map((m) => {
                            const checked = selectedTo.includes(m.agent)
                            return (
                              <button
                                key={m.agent}
                                type="button"
                                onClick={() => toggleRecipient(m.agent)}
                                aria-pressed={checked}
                                style={{ ...styles.toChip, ...(checked ? styles.toChipActive : {}) }}
                              >
                                {m.agent}
                              </button>
                            )
                          })}
                        </div>
                      )}

                      <textarea
                        aria-label="Steering message"
                        placeholder="Send a human steering message to the board…"
                        value={draft}
                        onChange={(e) => setDraft(e.target.value)}
                        onKeyDown={(e) => {
                          if ((e.metaKey || e.ctrlKey) && e.key === 'Enter') {
                            e.preventDefault()
                            void handleSend()
                          }
                        }}
                        rows={isPhone ? 2 : 3}
                        style={isPhone ? { ...styles.textarea, ...styles.textareaPhone } : styles.textarea}
                      />

                      <div style={styles.composerBottom}>
                        <label style={isPhone ? { ...styles.wakeCheckLabel, minHeight: 44 } : styles.wakeCheckLabel}>
                          <input
                            type="checkbox"
                            checked={wakeRecipients}
                            onChange={(e) => setWakeRecipients(e.target.checked)}
                          />
                          Wake recipients
                        </label>
                        <button
                          type="submit"
                          disabled={sending || !draft.trim()}
                          style={{
                            ...styles.sendBtn,
                            ...(isPhone ? styles.sendBtnPhone : {}),
                            opacity: sending || !draft.trim() ? 0.5 : 1,
                          }}
                        >
                          <Icon icon={ICON.send} size={isPhone ? 15 : 13} />
                          {sending ? 'Sending…' : 'Send'}
                        </button>
                      </div>
                    </form>
                  ) : (
                    <div style={isPhone ? { ...styles.composerClosed, ...styles.composerClosedPhone } : styles.composerClosed}>
                      Read-only audit view. The runner role is required to post human steering messages or pause/close boards.
                    </div>
                  )}
                </div>

                {/* Versioned Artifacts Drawer (full-screen sheet on phone, side drawer on >=768px) */}
                {drawerOpen && (
                  <aside
                    role={isPhone ? 'dialog' : undefined}
                    aria-modal={isPhone ? true : undefined}
                    style={isPhone ? styles.artifactSheetPhone : styles.artifactDrawer}
                    aria-label="Board artifacts"
                  >
                    <div style={isPhone ? { ...styles.drawerHeader, ...styles.drawerHeaderPhone } : styles.drawerHeader}>
                      <span style={styles.drawerTitle}>Versioned Artifacts</span>
                      <button
                        type="button"
                        style={isPhone ? { ...styles.iconBtn, ...styles.iconBtnPhone } : styles.iconBtn}
                        onClick={() => setDrawerOpen(false)}
                        aria-label="Close artifacts panel"
                      >
                        <Icon icon={ICON.close} size={isPhone ? 18 : 14} />
                      </button>
                    </div>

                    {artifactNames.length === 0 ? (
                      <div style={styles.listNote}>No artifacts have been posted to this board.</div>
                    ) : (
                      <>
                        <div style={styles.artifactList}>
                          {artifactNames.map((name) => {
                            const versions = artifactGroups.get(name) ?? []
                            const latest = versions[0]
                            const active = name === selectedArtifactName
                            return (
                              <button
                                key={name}
                                type="button"
                                onClick={() => openArtifact(name, latest?.version)}
                                style={{
                                  ...styles.artifactItem,
                                  ...(isPhone ? styles.artifactItemPhone : {}),
                                  ...(active ? styles.artifactItemActive : {}),
                                }}
                              >
                                <span style={styles.artifactItemName}>{name}</span>
                                <span style={styles.mutedText}>
                                  v{latest?.version} · {versions.length} {versions.length === 1 ? 'ver' : 'vers'}
                                </span>
                              </button>
                            )
                          })}
                        </div>

                        {selectedArtifactName && (
                          <div style={styles.artifactViewer}>
                            <div style={styles.artifactViewerHead}>
                              <strong style={{ fontSize: 13, minWidth: 0, overflowWrap: 'anywhere' }}>{selectedArtifactName}</strong>
                              <select
                                aria-label="Artifact version"
                                value={selectedArtifactVersion ?? ''}
                                onChange={(e) => {
                                  const v = Number(e.target.value)
                                  if (v > 0) openArtifact(selectedArtifactName, v)
                                }}
                                style={isPhone ? { ...styles.versionSelect, ...styles.versionSelectPhone } : styles.versionSelect}
                              >
                                {activeVersions.map((v) => (
                                  <option key={v.version} value={v.version}>
                                    v{v.version} ({formatBytes(v.sizeBytes)})
                                  </option>
                                ))}
                              </select>
                            </div>

                            {artifactLoading ? (
                              <div style={styles.listNote}>Decrypting & verifying artifact…</div>
                            ) : artifactError ? (
                              <div role="alert" style={styles.listError}>{artifactError}</div>
                            ) : decryptedArtifact ? (
                              <div style={styles.artifactDetailBody}>
                                <div style={styles.artifactBadges}>
                                  {decryptedArtifact.verified ? (
                                    <span style={styles.verifiedBadge}>
                                      <Icon icon={ICON.approval} size={11} />
                                      Verified ({decryptedArtifact.signatureAlg.toUpperCase()})
                                    </span>
                                  ) : (
                                    <span role="alert" style={styles.tamperBadge}>
                                      <Icon icon={ICON.warning} size={11} />
                                      Tamper warning
                                    </span>
                                  )}
                                  <span style={styles.mutedText}>{decryptedArtifact.contentType}</span>
                                  <span style={styles.mutedText}>{formatBytes(decryptedArtifact.sizeBytes)}</span>
                                </div>
                                <div style={styles.provenanceLine}>{decryptedArtifact.provenanceLabel}</div>
                                <div style={styles.shaBox} title={decryptedArtifact.plaintextSha384}>
                                  <span style={styles.shaLabel}>SHA-384</span>
                                  <code style={styles.shaCode}>{decryptedArtifact.plaintextSha384}</code>
                                </div>

                                {!decryptedArtifact.verified ? (
                                  <div role="alert" style={styles.tamperBody}>
                                    Artifact failed verification: {decryptedArtifact.verifyError}
                                  </div>
                                ) : decryptedArtifact.encoding === 'base64' ? (
                                  <div style={styles.listNote}>
                                    Binary artifact ({formatBytes(decryptedArtifact.sizeBytes)}, base64 encoded).
                                  </div>
                                ) : isMarkdownArtifact(decryptedArtifact.name, decryptedArtifact.contentType) ? (
                                  <>
                                    <div style={{ display: 'flex', justifyContent: 'flex-end', marginBottom: 6 }}>
                                      <button
                                        type="button"
                                        style={isPhone ? { ...styles.toChip, ...styles.toChipPhone } : styles.toChip}
                                        onClick={() => setRenderMarkdown((v) => !v)}
                                      >
                                        {renderMarkdown ? 'Show raw' : 'Render Markdown'}
                                      </button>
                                    </div>
                                    {renderMarkdown ? (
                                      <div className="ao-md" style={styles.mdBox}>
                                        <ReactMarkdown remarkPlugins={[remarkGfm]} components={MD_COMPONENTS}>
                                          {decryptedArtifact.content}
                                        </ReactMarkdown>
                                      </div>
                                    ) : (
                                      <pre style={styles.codeBox}><code>{decryptedArtifact.content}</code></pre>
                                    )}
                                  </>
                                ) : (
                                  <pre style={styles.codeBox}><code>{decryptedArtifact.content}</code></pre>
                                )}
                              </div>
                            ) : null}
                          </div>
                        )}
                      </>
                    )}
                  </aside>
                )}
              </div>
            </div>
          ) : null}
        </section>
      )}
    </div>
  )
}

const styles: Record<string, CSSProperties> = {
  root: { flex: 1, display: 'flex', overflow: 'hidden', minHeight: 0, minWidth: 0 },
  listPane: {
    width: 300, flexShrink: 0, borderRight: '1px solid var(--ds-border)',
    display: 'flex', flexDirection: 'column', overflow: 'hidden', background: ds.surface,
  },
  listPanePhone: {
    width: '100%', flex: 1, borderRight: 'none', minWidth: 0,
  },
  listHeader: { padding: '12px 12px 10px', borderBottom: '1px solid var(--ds-border)', display: 'flex', flexDirection: 'column', gap: 8 },
  listHeaderPhone: { padding: '10px 12px', gap: 10 },
  listHeaderRow: { display: 'flex', alignItems: 'center', justifyContent: 'space-between' },
  listTitle: { fontSize: 11, fontWeight: 700, textTransform: 'uppercase', letterSpacing: '0.08em', color: ds.textSecondary },
  filters: { display: 'flex', gap: 6 },
  filterSelect: {
    flex: 1, minWidth: 0, height: 28, borderRadius: 6, border: '1px solid var(--ds-border)',
    background: ds.bg, color: ds.textPrimary, fontSize: 12, padding: '0 6px',
  },
  filterSelectPhone: {
    height: 44, minHeight: 44, fontSize: 16, padding: '0 10px',
  },
  listScroll: { flex: 1, overflowY: 'auto' },
  listNote: { padding: 14, fontSize: 12, color: ds.textSecondary, lineHeight: 1.5 },
  listError: { padding: 14, fontSize: 12, color: ds.error },
  boardRow: {
    width: '100%', textAlign: 'left', background: 'transparent', border: 'none',
    borderBottom: '1px solid var(--ds-border)', padding: '10px 12px', cursor: 'pointer',
    display: 'flex', flexDirection: 'column', gap: 5, color: ds.textPrimary,
  },
  boardRowPhone: {
    padding: '12px 14px', minHeight: 44, gap: 6,
  },
  boardRowActive: { background: 'rgba(59,130,246,.12)' },
  boardRowTop: { display: 'flex', alignItems: 'flex-start', justifyContent: 'space-between', gap: 8 },
  boardTopic: { fontSize: 13, fontWeight: 600, color: ds.textPrimary, lineHeight: 1.3, minWidth: 0, overflowWrap: 'anywhere' },
  boardRowMeta: { display: 'flex', alignItems: 'center', gap: 6, flexWrap: 'wrap', fontSize: 11, color: ds.textSecondary },
  boardRowStats: { display: 'flex', alignItems: 'center', gap: 10, flexWrap: 'wrap', fontSize: 11, color: ds.textMuted },
  pill: { fontSize: 10, fontWeight: 700, padding: '2px 7px', borderRadius: 999, flexShrink: 0, textTransform: 'uppercase', letterSpacing: '0.04em' },
  kindPill: {
    fontSize: 10, fontWeight: 600, padding: '1px 6px', borderRadius: 4,
    border: '1px solid var(--ds-border)', color: ds.textSecondary, textTransform: 'uppercase',
  },
  detailPane: { flex: 1, display: 'flex', flexDirection: 'column', minWidth: 0, overflow: 'hidden' },
  detailInner: { flex: 1, display: 'flex', flexDirection: 'column', minHeight: 0, minWidth: 0, overflow: 'hidden' },
  centerMsg: { flex: 1, display: 'flex', alignItems: 'center', justifyContent: 'center', color: ds.textSecondary, fontSize: 13 },
  centerErr: { flex: 1, display: 'flex', alignItems: 'center', justifyContent: 'center', color: ds.error, fontSize: 13, padding: 24 },
  detailHeader: {
    padding: '14px 20px', borderBottom: '1px solid var(--ds-border)',
    display: 'flex', alignItems: 'flex-start', justifyContent: 'space-between', gap: 16, flexWrap: 'wrap',
  },
  detailHeaderPhone: {
    position: 'sticky', top: 0, zIndex: 10, background: ds.surface,
    borderBottom: '1px solid var(--ds-border)', padding: '6px 12px 10px',
    display: 'flex', flexDirection: 'column', gap: 6, flexShrink: 0,
  },
  mobileHeaderTop: {
    display: 'flex', alignItems: 'center', justifyContent: 'space-between', gap: 8, minHeight: 44,
  },
  mobileBackLink: {
    display: 'inline-flex', alignItems: 'center', gap: 6, minHeight: 44, minWidth: 44,
    padding: '0 4px', fontSize: 14, fontWeight: 600, color: ds.accent, textDecoration: 'none', flexShrink: 0,
  },
  mobileHeaderActions: {
    display: 'flex', alignItems: 'center', gap: 6, flexShrink: 0,
  },
  mobileTopicRow: {
    display: 'flex', alignItems: 'flex-start', gap: 8, minWidth: 0,
  },
  detailTitleRow: { display: 'flex', alignItems: 'center', gap: 8, flexWrap: 'wrap' },
  detailTitle: { margin: 0, fontSize: 17, fontWeight: 700, color: ds.textPrimary },
  detailTitlePhone: {
    margin: 0, fontSize: 15, fontWeight: 700, color: ds.textPrimary, lineHeight: 1.3,
    flex: 1, minWidth: 0, overflowWrap: 'anywhere',
    display: '-webkit-box', WebkitLineClamp: 2, WebkitBoxOrient: 'vertical', overflow: 'hidden',
  },
  detailSub: { marginTop: 4, display: 'flex', alignItems: 'center', gap: 6, flexWrap: 'wrap', fontSize: 12, color: ds.textSecondary },
  detailSubPhone: { display: 'flex', alignItems: 'center', gap: 6, flexWrap: 'wrap', fontSize: 11, color: ds.textMuted },
  headerActions: { display: 'flex', alignItems: 'center', gap: 8, flexShrink: 0 },
  btnPhone: { minHeight: 44, padding: '8px 12px', fontSize: 13 },
  overflowWrap: { position: 'relative' },
  overflowBtn: { width: 44, height: 44, padding: 0, justifyContent: 'center' },
  overflowMenu: {
    position: 'absolute', top: 'calc(100% + 4px)', right: 0, minWidth: 180, zIndex: 30,
    background: ds.surface, border: '1px solid var(--ds-border)', borderRadius: 8,
    boxShadow: 'var(--ds-card-shadow-hover)', padding: 4, display: 'flex', flexDirection: 'column', gap: 2,
  },
  overflowMenuItem: {
    display: 'flex', alignItems: 'center', gap: 8, width: '100%', minHeight: 44, padding: '0 12px',
    background: 'transparent', border: 'none', borderRadius: 6, color: ds.textPrimary,
    fontSize: 14, fontWeight: 500, textAlign: 'left', cursor: 'pointer',
  },
  liveChip: {
    display: 'inline-flex', alignItems: 'center', gap: 5, fontSize: 11, fontWeight: 600,
    color: ds.success, background: 'rgba(34,197,94,.12)', padding: '2px 8px', borderRadius: 999, flexShrink: 0,
  },
  liveDot: { width: 6, height: 6, borderRadius: '50%', background: 'var(--ds-success)' },
  membersBar: {
    padding: '8px 20px', borderBottom: '1px solid var(--ds-border)', background: ds.surface,
    display: 'flex', alignItems: 'center', gap: 6, flexWrap: 'wrap', fontSize: 12, flexShrink: 0,
  },
  membersBarPhone: {
    padding: '6px 12px', flexWrap: 'nowrap', whiteSpace: 'nowrap', maxWidth: '100%',
  },
  membersLabel: { color: ds.textMuted, fontWeight: 600, fontSize: 11, textTransform: 'uppercase', flexShrink: 0 },
  memberChip: {
    display: 'inline-flex', alignItems: 'center', gap: 4, padding: '2px 8px', borderRadius: 999,
    border: '1px solid var(--ds-border)', background: ds.bg, color: ds.textPrimary, fontSize: 11, flexShrink: 0,
  },
  runningBadge: { color: ds.accent, fontWeight: 700 },
  activeRunsBar: {
    display: 'flex',
    alignItems: 'center',
    gap: 6,
    flexWrap: 'wrap',
    padding: '8px 20px',
    borderBottom: '1px solid var(--ds-border)',
    background: ds.surface,
    fontSize: 12,
    flexShrink: 0,
  },
  activeRunChip: {
    display: 'inline-flex',
    alignItems: 'center',
    gap: 6,
    padding: '2px 8px',
    borderRadius: 999,
    background: 'rgba(59,130,246,.16)',
    color: ds.accent,
    fontWeight: 600,
    textDecoration: 'none',
  },
  runningDot: { width: 6, height: 6, borderRadius: '50%', background: ds.accent },
  wakingTag: { fontSize: 10, color: ds.accent, fontWeight: 700, marginLeft: 2 },
  alertBanner: { padding: '8px 20px', background: 'rgba(239,68,68,.12)', color: ds.error, fontSize: 12, borderBottom: '1px solid var(--ds-border)' },
  contentSplit: { flex: 1, display: 'flex', minHeight: 0, minWidth: 0, overflow: 'hidden' },
  timelineCol: { flex: 1, display: 'flex', flexDirection: 'column', minWidth: 0, overflow: 'hidden' },
  timeline: { flex: 1, overflowY: 'auto', padding: '16px 20px', display: 'flex', flexDirection: 'column', gap: 12 },
  timelinePhone: { padding: 12, gap: 10 },
  emptyTimeline: { textAlign: 'center', color: ds.textMuted, fontSize: 13, padding: '40px 16px' },
  msgCard: {
    border: '1px solid var(--ds-border)', borderRadius: 8, padding: '12px 14px',
    background: ds.surface, display: 'flex', flexDirection: 'column', gap: 6, minWidth: 0,
  },
  msgCardPhone: { padding: 12 },
  msgCardHuman: { borderLeft: '3px solid var(--ds-accent)' },
  msgCardTampered: { border: '1px solid var(--ds-error)', background: 'rgba(239,68,68,.06)' },
  msgHeader: { display: 'flex', alignItems: 'center', gap: 6, flexWrap: 'wrap', fontSize: 12 },
  senderBadge: { display: 'inline-flex', alignItems: 'center', gap: 4, padding: '2px 7px', borderRadius: 4, fontSize: 11, fontWeight: 700 },
  senderHuman: { background: 'rgba(139,92,246,.18)', color: '#c4b5fd' },
  senderAgent: { background: 'rgba(59,130,246,.18)', color: ds.accent },
  senderName: { fontWeight: 600, color: ds.textPrimary, overflowWrap: 'anywhere' },
  runChipLink: { fontSize: 11, color: ds.accent, textDecoration: 'none', fontFamily: 'ui-monospace, monospace' },
  allPill: { fontSize: 10, padding: '2px 6px', borderRadius: 999, background: 'rgba(148,163,184,.14)', color: ds.textSecondary },
  narrowedPill: { fontSize: 10, fontWeight: 600, padding: '2px 7px', borderRadius: 999, background: 'rgba(245,158,11,.16)', color: ds.warning, overflowWrap: 'anywhere' },
  verifiedBadge: {
    display: 'inline-flex', alignItems: 'center', gap: 4, fontSize: 10, fontWeight: 700,
    padding: '2px 7px', borderRadius: 999, background: 'rgba(34,197,94,.14)', color: ds.success,
  },
  tamperBadge: {
    display: 'inline-flex', alignItems: 'center', gap: 4, fontSize: 10, fontWeight: 700,
    padding: '2px 7px', borderRadius: 999, background: 'rgba(239,68,68,.18)', color: ds.error,
  },
  msgMetaRight: { marginLeft: 'auto', fontSize: 11, color: ds.textMuted },
  provenanceLine: { fontSize: 11, color: ds.textMuted },
  provenanceLinePhone: {
    fontSize: 11, color: ds.textMuted, overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap',
  },
  msgBody: { fontSize: 13, lineHeight: 1.55, color: ds.textPrimary, overflowWrap: 'anywhere', minWidth: 0 },
  tamperBody: { fontSize: 12, color: ds.error, padding: '8px 10px', borderRadius: 6, background: 'rgba(239,68,68,.10)' },
  artifactRefsRow: { display: 'flex', gap: 6, flexWrap: 'wrap', marginTop: 4 },
  artifactRefBtn: {
    display: 'inline-flex', alignItems: 'center', gap: 5, fontSize: 11, padding: '4px 8px',
    borderRadius: 6, border: '1px solid var(--ds-border)', background: ds.bg, color: ds.accent, cursor: 'pointer',
  },
  artifactRefBtnPhone: { minHeight: 44, padding: '8px 12px', fontSize: 12 },
  wakesRow: { display: 'flex', gap: 6, flexWrap: 'wrap', marginTop: 4 },
  wakePill: { fontSize: 11, fontWeight: 600, padding: '2px 8px', borderRadius: 999 },
  composer: {
    borderTop: '1px solid var(--ds-border)', background: ds.surface, padding: '12px 20px',
    display: 'flex', flexDirection: 'column', gap: 8, flexShrink: 0,
  },
  composerPhone: {
    position: 'sticky', bottom: 0, zIndex: 10,
    padding: '8px 12px calc(10px + env(safe-area-inset-bottom))', gap: 8,
  },
  composerClosed: {
    borderTop: '1px solid var(--ds-border)', background: ds.surface, padding: '12px 20px',
    fontSize: 12, color: ds.textSecondary, flexShrink: 0,
  },
  composerClosedPhone: {
    padding: '12px 12px calc(12px + env(safe-area-inset-bottom))',
  },
  composerToPhoneWrap: { display: 'flex', flexDirection: 'column', gap: 6 },
  toToggleBtn: {
    display: 'inline-flex', alignItems: 'center', justifyContent: 'space-between', gap: 6,
    alignSelf: 'flex-start', minHeight: 44, padding: '0 12px', borderRadius: 8,
    border: '1px solid var(--ds-border)', background: ds.bg, color: ds.textSecondary,
    fontSize: 13, fontWeight: 500, cursor: 'pointer',
  },
  composerTop: { display: 'flex', alignItems: 'center', gap: 6, flexWrap: 'wrap' },
  composerLabel: { fontSize: 11, fontWeight: 600, color: ds.textMuted },
  toChip: {
    fontSize: 11, padding: '3px 8px', borderRadius: 999, border: '1px solid var(--ds-border)',
    background: ds.bg, color: ds.textSecondary, cursor: 'pointer',
  },
  toChipPhone: { minHeight: 44, padding: '0 14px', fontSize: 13, display: 'inline-flex', alignItems: 'center' },
  toChipActive: { border: '1px solid var(--ds-accent)', color: ds.accent, background: 'rgba(59,130,246,.14)' },
  textarea: {
    width: '100%', boxSizing: 'border-box', borderRadius: 6, border: '1px solid var(--ds-border)',
    background: ds.bg, color: ds.textPrimary, padding: '8px 10px', fontSize: 13, resize: 'vertical',
    fontFamily: 'inherit',
  },
  textareaPhone: { fontSize: 16, minHeight: 44, padding: '10px 12px' },
  composerBottom: { display: 'flex', alignItems: 'center', justifyContent: 'space-between', gap: 12, flexWrap: 'wrap' },
  wakeCheckLabel: { display: 'inline-flex', alignItems: 'center', gap: 6, fontSize: 12, color: ds.textSecondary, cursor: 'pointer' },
  sendBtn: {
    display: 'inline-flex', alignItems: 'center', justifyContent: 'center', gap: 6, padding: '7px 14px', borderRadius: 6,
    border: 'none', background: ds.accent, color: '#fff', fontSize: 12, fontWeight: 600, cursor: 'pointer',
  },
  sendBtnPhone: { minHeight: 44, minWidth: 88, padding: '10px 18px', fontSize: 14 },
  secondaryBtn: {
    display: 'inline-flex', alignItems: 'center', gap: 5, padding: '6px 10px', borderRadius: 6,
    border: '1px solid var(--ds-border)', background: ds.surface, color: ds.textPrimary, fontSize: 12, fontWeight: 500, cursor: 'pointer',
  },
  dangerBtn: {
    display: 'inline-flex', alignItems: 'center', gap: 5, padding: '6px 10px', borderRadius: 6,
    border: '1px solid rgba(239,68,68,.4)', background: 'rgba(239,68,68,.12)', color: ds.error, fontSize: 12, fontWeight: 600, cursor: 'pointer',
  },
  iconBtn: {
    width: 26, height: 26, borderRadius: 6, border: 'none', background: 'transparent',
    color: ds.textSecondary, cursor: 'pointer', display: 'inline-flex', alignItems: 'center', justifyContent: 'center',
  },
  iconBtnPhone: { width: 44, height: 44 },
  link: { color: ds.accent, textDecoration: 'none' },
  mutedText: { fontSize: 11, color: ds.textMuted },
  artifactDrawer: {
    width: 380, flexShrink: 0, borderLeft: '1px solid var(--ds-border)', background: ds.surface,
    display: 'flex', flexDirection: 'column', overflow: 'hidden',
  },
  artifactSheetPhone: {
    position: 'fixed', inset: 0, zIndex: 60, width: '100%', background: ds.surface,
    display: 'flex', flexDirection: 'column', overflow: 'hidden',
    paddingTop: 'env(safe-area-inset-top)', paddingBottom: 'env(safe-area-inset-bottom)',
  },
  drawerHeader: {
    padding: '10px 14px', borderBottom: '1px solid var(--ds-border)',
    display: 'flex', alignItems: 'center', justifyContent: 'space-between',
  },
  drawerHeaderPhone: { padding: '6px 12px', minHeight: 52 },
  drawerTitle: { fontSize: 12, fontWeight: 700, textTransform: 'uppercase', letterSpacing: '0.06em', color: ds.textSecondary },
  artifactList: { maxHeight: 160, overflowY: 'auto', borderBottom: '1px solid var(--ds-border)' },
  artifactItem: {
    width: '100%', textAlign: 'left', background: 'transparent', border: 'none',
    borderBottom: '1px solid var(--ds-border)', padding: '8px 14px', cursor: 'pointer',
    display: 'flex', alignItems: 'center', justifyContent: 'space-between', gap: 8, color: ds.textPrimary,
  },
  artifactItemPhone: { minHeight: 44, padding: '10px 14px' },
  artifactItemActive: { background: 'rgba(59,130,246,.12)' },
  artifactItemName: { fontSize: 12, fontWeight: 600, overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap' },
  artifactViewer: { flex: 1, overflowY: 'auto', padding: 14, display: 'flex', flexDirection: 'column', gap: 10 },
  artifactViewerHead: { display: 'flex', alignItems: 'center', justifyContent: 'space-between', gap: 8, flexWrap: 'wrap' },
  versionSelect: {
    height: 26, borderRadius: 6, border: '1px solid var(--ds-border)', background: ds.bg,
    color: ds.textPrimary, fontSize: 11, padding: '0 6px',
  },
  versionSelectPhone: { height: 44, minHeight: 44, fontSize: 16, padding: '0 10px' },
  artifactDetailBody: { display: 'flex', flexDirection: 'column', gap: 8 },
  artifactBadges: { display: 'flex', alignItems: 'center', gap: 6, flexWrap: 'wrap' },
  shaBox: {
    display: 'flex', flexDirection: 'column', gap: 2, padding: '6px 8px', borderRadius: 6,
    background: ds.bg, border: '1px solid var(--ds-border)',
  },
  shaLabel: { fontSize: 10, fontWeight: 700, color: ds.textMuted, textTransform: 'uppercase' },
  shaCode: { fontSize: 10, fontFamily: 'ui-monospace, monospace', color: ds.textSecondary, wordBreak: 'break-all' },
  mdBox: {
    padding: 10, borderRadius: 6, background: ds.bg, border: '1px solid var(--ds-border)',
    fontSize: 12, lineHeight: 1.55, color: ds.textPrimary, overflowWrap: 'anywhere',
  },
  codeBox: {
    margin: 0, padding: 10, borderRadius: 6, background: ds.bg, border: '1px solid var(--ds-border)',
    fontSize: 11, fontFamily: 'ui-monospace, monospace', color: ds.textPrimary, overflowX: 'auto', whiteSpace: 'pre-wrap',
  },
}
