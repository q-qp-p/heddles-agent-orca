/**
 * RunsView — one table for every run: live runs (AgentRun resources in the
 * cluster) merged with archived runs (read from PostgreSQL). The two are
 * different data sources, so they are fetched separately and merged here; when
 * a run is in both, the live copy wins. Filters: search, status, agent, source.
 * Clicking a row opens the live or the archived detail view for that run.
 *
 * Honours better-layout §5 (progressive disclosure — filter bar collapses on
 * narrow viewports), better-accessibility §5 (keyboard operable sort buttons),
 * better-accessibility §9 (redundant status cue via StatusBadge icon+color), and
 * better-typography §11 (tabular-nums for stable numeric columns).
 */
import { useEffect, useState, useCallback, useMemo, useRef } from 'react'
import {
  listRunHistory,
  listRuns,
  type AgentRunSummary,
  type RunHistorySummary,
} from '../api/sse'
import { StatusBadge } from './StatusBadge'
import { DESIGN, ds } from '../lib/designSystem'
import { Icon, ICON } from '../lib/icons'
import { PageHeader, EmptyState, ScrollTable } from '../lib/layout'
import { useViewport } from '../lib/viewport'
import { channelLabel, parseRunInput, runTitle } from '../lib/runText'
import { nestRuns } from '../lib/runTree'
import { duration, timeAgo } from '../lib/time'

const PAGE_SIZES = [10, 20, 50, 100]
/** The most rows one history request returns (the server caps `limit` here). */
const HISTORY_CHUNK = 200
const PHASE_OPTIONS = ['', 'Pending', 'Running', 'Succeeded', 'Failed', 'HandedOff', 'WaitingForInput']

type SortKey = 'request' | 'agent' | 'status' | 'cost' | 'started' | 'duration'
type SortDir = 'asc' | 'desc'
export type RunSource = 'live' | 'archived'
type SourceFilter = '' | RunSource
/** Who started a run: a person (or an API call), or an AgentSchedule on its own. */
type StartedByFilter = '' | 'people' | 'schedule'

/** A run from either source, tagged with where it came from. */
type RunRow = RunHistorySummary & { source: RunSource; trigger?: string }

interface Props {
  /** Open a run's detail view: the live view or the archived one. */
  onNavigateToRun: (runName: string, namespace: string, source: RunSource) => void
  /** Workspace to list; empty means all. */
  namespace?: string
  /** Start with the agent filter set, for links from the fleet overview. */
  initialAgent?: string
}

export function RunsView({ onNavigateToRun, namespace = '', initialAgent = '' }: Props) {
  const { isPhone } = useViewport()
  const [live, setLive] = useState<AgentRunSummary[]>([])
  const [liveError, setLiveError] = useState<string | null>(null)
  const [sourceFilter, setSourceFilter] = useState<SourceFilter>('')
  const [startedBy, setStartedBy] = useState<StartedByFilter>('')
  const [filtersOpen, setFiltersOpen] = useState(false)
  const [pageSize, setPageSize] = useState(PAGE_SIZES[0])
  const [pageIndex, setPageIndex] = useState(0)
  /** The newest archived runs, as far back as the current page needs. */
  const [history, setHistory] = useState<{ runs: RunHistorySummary[]; total: number }>({ runs: [], total: 0 })
  const [filters, setFilters] = useState({ phase: '', agentRef: initialAgent, search: '' })
  const [loading, setLoading] = useState(false)
  const [error, setError] = useState<string | null>(null)
  const [notConfigured, setNotConfigured] = useState(false)
  const [lastSynced, setLastSynced] = useState<Date | null>(null)
  const [sortKey, setSortKey] = useState<SortKey>('started')
  const [sortDir, setSortDir] = useState<SortDir>('desc')

  // A response for a page or filter the user has since left is dropped.
  const query = JSON.stringify([pageIndex, pageSize, filters, namespace])
  const latestQuery = useRef(query)
  latestQuery.current = query

  const load = useCallback(async () => {
    setLoading(true)
    setError(null)
    let liveRuns: AgentRunSummary[] = []
    let liveFailure: string | null = null
    try {
      liveRuns = await listRuns(namespace)
    } catch (e: any) {
      liveFailure = e?.message ?? String(e)
    }
    try {
      // Live and archived runs are paged together, so read the archive from the
      // newest run through the end of this page. Archived copies of live runs
      // are dropped when merging, hence the extra liveRuns.length.
      const needed = (pageIndex + 1) * pageSize + liveRuns.length
      const rows: RunHistorySummary[] = []
      let total = 0
      let received = 0
      do {
        const data = await listRunHistory({
          limit: Math.min(HISTORY_CHUNK, needed - rows.length),
          offset: rows.length,
          phase: filters.phase,
          agentRef: filters.agentRef,
          search: filters.search,
          namespace,
        })
        // An older/empty archive may serialize `runs` as null.
        const batch = data.runs ?? []
        received = batch.length
        rows.push(...batch)
        total = data.total
      } while (received > 0 && rows.length < needed && rows.length < total)
      if (latestQuery.current !== query) return
      setNotConfigured(false)
      setHistory({ runs: rows, total })
    } catch (e: any) {
      if (latestQuery.current !== query) return
      const msg = e?.message ?? String(e)
      // 503 with "not configured" body means the PostgreSQL archive is not wired.
      if (msg.includes('503') || msg.includes('not configured')) {
        setNotConfigured(true)
        setError(null)
      } else {
        setNotConfigured(false)
        setError(msg)
      }
    }
    if (!liveFailure) setLive(liveRuns)
    setLiveError(liveFailure)
    setLoading(false)
    setLastSynced(new Date())
  }, [query])

  useEffect(() => {
    void load()
    const id = setInterval(() => void load(), 5000)
    return () => clearInterval(id)
  }, [load])

  // Re-fetch when the tab regains focus/visibility so history recovers within
  // the poll window after a controller restart or transient outage.
  useEffect(() => {
    const onVisible = () => { if (document.visibilityState === 'visible') void load() }
    document.addEventListener('visibilitychange', onVisible)
    return () => document.removeEventListener('visibilitychange', onVisible)
  }, [load])

  // A changed filter starts again from the newest runs.
  const handleFilterChange = (key: string, value: string) => {
    setPageIndex(0)
    setFilters((prev) => ({ ...prev, [key]: value }))
  }

  const handleApply = () => {
    setPageIndex(0)
    void load()
  }

  const archived = history.runs

  // Merge both sources. Archived rows are already filtered by the server; live
  // rows are filtered here with the same criteria. A run present in both is
  // shown once, as live (even when the filters hide the live copy).
  const runs = useMemo<RunRow[]>(() => {
    const phase = filters.phase
    const agent = filters.agentRef.trim().toLowerCase()
    const search = filters.search.trim().toLowerCase()
    const liveRows: RunRow[] = live
      .filter((r) => (!phase || r.phase === phase)
        && (!agent || r.agentRef.toLowerCase().includes(agent))
        && (!search || r.name.toLowerCase().includes(search) || (r.input ?? '').toLowerCase().includes(search))
        && (startedBy === '' || (startedBy === 'schedule') === (r.trigger === 'schedule')))
      .map((r) => ({ ...r, source: 'live' as const }))
    const allLiveKeys = new Set(live.map((r) => `${r.namespace}/${r.name}`))
    // Archived runs do not record how they started, so they are not "scheduled".
    const archivedRows: RunRow[] = archived
      .filter((r) => !allLiveKeys.has(`${r.namespace}/${r.name}`) && startedBy !== 'schedule')
      .map((r) => ({ ...r, source: 'archived' as const }))
    return [...liveRows, ...archivedRows].filter((r) => !sourceFilter || r.source === sourceFilter)
  }, [live, archived, filters, sourceFilter, startedBy])

  // Pages are cut newest first. A live run with no start time has only just
  // been created, so it counts as the newest.
  const pageRuns = useMemo(() => {
    const startedAt = (r: RunRow) =>
      r.startTime ? new Date(r.startTime).getTime() : r.source === 'live' ? Number.MAX_SAFE_INTEGER : 0
    const start = pageIndex * pageSize
    return [...runs].sort((a, b) => startedAt(b) - startedAt(a)).slice(start, start + pageSize)
  }, [runs, pageIndex, pageSize])

  // Sort the current page's rows (local sort — better for responsiveness than
  // re-querying the server for a column click).
  const sorted = useMemo(() => {
    const rows = [...pageRuns]
    const dir = sortDir === 'asc' ? 1 : -1
    rows.sort((a, b) => {
      let av: string | number, bv: string | number
      switch (sortKey) {
        case 'cost':
          av = parseFloat(a.spendUSD) || 0
          bv = parseFloat(b.spendUSD) || 0
          break
        case 'started':
          av = a.startTime ? new Date(a.startTime).getTime() : 0
          bv = b.startTime ? new Date(b.startTime).getTime() : 0
          break
        case 'duration':
          av = elapsedMs(a)
          bv = elapsedMs(b)
          break
        case 'agent':
          av = a.agentRef; bv = b.agentRef; break
        case 'status':
          av = a.phase; bv = b.phase; break
        default:
          av = runTitle(a.input, a.name).toLowerCase(); bv = runTitle(b.input, b.name).toLowerCase(); break
      }
      if (typeof av === 'number' && typeof bv === 'number') {
        return av === bv ? 0 : av > bv ? dir : -dir
      }
      return av === bv ? 0 : String(av) > String(bv) ? dir : -dir
    })
    return rows
  }, [pageRuns, sortKey, sortDir])

  const toggleSort = (key: SortKey) => {
    if (sortKey === key) {
      setSortDir(sortDir === 'asc' ? 'desc' : 'asc')
    } else {
      setSortKey(key)
      setSortDir(key === 'started' ? 'desc' : 'asc')
    }
  }

  const tree = useMemo(() => nestRuns(sorted), [sorted])
  const [expanded, setExpanded] = useState<Set<string>>(new Set())
  const toggleExpanded = (key: string) => setExpanded((prev) => {
    const next = new Set(prev)
    if (!next.delete(key)) next.add(key)
    return next
  })
  const manyNamespaces = new Set(runs.map((r) => r.namespace)).size > 1

  const filtered = Boolean(filters.phase || filters.agentRef || filters.search || sourceFilter || startedBy)
  const activeFilterCount =
    (filters.phase ? 1 : 0) +
    (sourceFilter ? 1 : 0) +
    (startedBy ? 1 : 0) +
    (filters.agentRef.trim() ? 1 : 0)
  const archivedShown = runs.filter((r) => r.source === 'archived').length
  const liveShown = runs.length - archivedShown
  const noArchived = sourceFilter === 'live' || startedBy === 'schedule'
  const total = liveShown + (noArchived ? 0 : Math.max(history.total - (archived.length - archivedShown), archivedShown))
  const firstRun = !loading && !filtered && !notConfigured && !error && !liveError && runs.length === 0

  const totalPages = Math.ceil(total / pageSize)
  const currentPage = totalPages > 0 ? pageIndex + 1 : 0

  // Runs can disappear (retention, deletion) while a later page is open.
  useEffect(() => {
    if (!loading && totalPages > 0 && pageIndex >= totalPages) setPageIndex(totalPages - 1)
  }, [loading, totalPages, pageIndex])

  const handleReset = () => {
    setFilters({ phase: '', agentRef: '', search: '' })
    setSourceFilter('')
    setStartedBy('')
    setPageIndex(0)
    setTimeout(() => void load(), 0)
  }

  // Both sources failed: nothing to show. One failing is reported inline below.
  if (error && liveError && !loading) {
    return (
      <div style={s.empty}>
        <Icon icon={ICON.warning} size={36} ariaHidden style={{ color: 'var(--ds-error)' }} />
        <div style={s.emptyTitle}>Failed to load runs</div>
        <div style={s.emptyBody}>{error}</div>
        <button type="button" style={isPhone ? { ...s.retryBtn, minHeight: 44 } : s.retryBtn} onClick={() => void load()}>
          <Icon icon={ICON.retry} size={12} ariaHidden style={{ marginRight: 4 }} /> Retry
        </button>
      </div>
    )
  }

  return (
    <div style={isPhone ? { ...s.root, ...s.rootPhone } : s.root}>
      <div style={{ margin: isPhone ? '0 -12px' : `0 -${DESIGN.space.xl}px`, flexShrink: 0 }}>
        <PageHeader
          title="Runs"
          description="Every run of your agents, running now and finished. Open one to see its output, cost and what the agent did."
        />
      </div>
      {notConfigured && (
        <div role="note" style={s.note}>
          Past runs are not being kept, so only runs still in the cluster are listed. A platform admin
          can turn on run history by connecting a database (<code style={s.code}>PG_DSN</code> on the operator).
        </div>
      )}
      {error && <div role="alert" style={s.note}>Could not load past runs: {error}</div>}
      {liveError && <div role="alert" style={s.note}>Could not load live runs: {liveError}</div>}
      {firstRun ? (
        <EmptyState icon={ICON.runs} title="No runs yet">
          Runs appear here once an agent has been started. Open Agents, pick a published agent and send it a message to create your first run.
        </EmptyState>
      ) : (<>
      {/* Filter bar */}
      {isPhone ? (
        <div style={s.mobileFilterCard}>
          <div style={s.mobileSearchRow}>
            <input
              type="text"
              placeholder="Search runs…"
              value={filters.search}
              onChange={(e) => handleFilterChange('search', e.target.value)}
              onKeyDown={(e) => { if (e.key === 'Enter') handleApply() }}
              style={{ ...s.searchInput, ...s.mobileSearchInput, ...(loading ? { opacity: 0.6 } : {}) }}
              aria-label="Search runs"
            />
            <button
              type="button"
              style={{
                ...s.mobileFilterToggle,
                ...(filtersOpen || activeFilterCount > 0 ? s.mobileFilterToggleActive : {}),
              }}
              aria-expanded={filtersOpen}
              aria-controls="runs-filters-panel"
              onClick={() => setFiltersOpen((o) => !o)}
            >
              Filters{activeFilterCount > 0 ? ` (${activeFilterCount})` : ''}
            </button>
          </div>
          {filtersOpen && (
            <div id="runs-filters-panel" style={s.mobileFilterPanel}>
              <div style={s.mobileFilterGrid}>
                <div style={s.mobileFilterGroup}>
                  <label style={s.filterLabel}>Status</label>
                  <select
                    value={filters.phase}
                    onChange={(e) => handleFilterChange('phase', e.target.value)}
                    style={{ ...s.select, ...s.mobileField }}
                    aria-label="Filter by status"
                  >
                    {PHASE_OPTIONS.map((p) => (
                      <option key={p || 'all'} value={p}>{p || 'All statuses'}</option>
                    ))}
                  </select>
                </div>
                <div style={s.mobileFilterGroup}>
                  <label style={s.filterLabel}>Source</label>
                  <select
                    value={sourceFilter}
                    onChange={(e) => { setSourceFilter(e.target.value as SourceFilter); setPageIndex(0) }}
                    style={{ ...s.select, ...s.mobileField }}
                    aria-label="Filter by source"
                  >
                    <option value="">Live and past</option>
                    <option value="live">Live only</option>
                    <option value="archived">Past only</option>
                  </select>
                </div>
                <div style={s.mobileFilterGroup}>
                  <label style={s.filterLabel}>Started by</label>
                  <select
                    value={startedBy}
                    onChange={(e) => { setStartedBy(e.target.value as StartedByFilter); setPageIndex(0) }}
                    style={{ ...s.select, ...s.mobileField }}
                    aria-label="Filter by who started the run"
                  >
                    <option value="">Anyone</option>
                    <option value="people">People</option>
                    <option value="schedule">Schedules</option>
                  </select>
                </div>
                <div style={s.mobileFilterGroup}>
                  <label style={s.filterLabel}>Agent</label>
                  <input
                    type="text"
                    placeholder="Agent name…"
                    value={filters.agentRef}
                    onChange={(e) => handleFilterChange('agentRef', e.target.value)}
                    style={{ ...s.textInput, ...s.mobileField }}
                    aria-label="Filter by agent"
                  />
                </div>
              </div>
              <div style={s.mobileFilterActions}>
                <button
                  type="button"
                  style={{ ...s.applyBtn, ...s.mobileActionBtn, opacity: loading ? 0.5 : 1 }}
                  disabled={loading}
                  onClick={handleApply}
                  aria-label="Apply filters"
                >
                  <Icon icon={ICON.search} size={12} ariaHidden style={{ marginRight: 4 }} /> Apply
                </button>
                <button
                  type="button"
                  style={{ ...s.resetBtn, ...s.mobileActionBtn }}
                  onClick={handleReset}
                  aria-label="Reset filters"
                >
                  Reset
                </button>
              </div>
            </div>
          )}
        </div>
      ) : (
        <div style={s.filterBar}>
          <div style={s.filterGroup}>
            <label style={s.filterLabel}>Search</label>
            <input
              type="text"
              placeholder="Request or run name…"
              value={filters.search}
              onChange={(e) => handleFilterChange('search', e.target.value)}
              style={{ ...s.searchInput, ...(loading ? { opacity: 0.6 } : {}) }}
              aria-label="Search runs"
            />
          </div>
          <div style={s.filterGroup}>
            <label style={s.filterLabel}>Status</label>
            <select
              value={filters.phase}
              onChange={(e) => handleFilterChange('phase', e.target.value)}
              style={s.select}
              aria-label="Filter by status"
            >
              {PHASE_OPTIONS.map((p) => (
                <option key={p || 'all'} value={p}>{p || 'All statuses'}</option>
              ))}
            </select>
          </div>
          <div style={s.filterGroup}>
            <label style={s.filterLabel}>Source</label>
            <select
              value={sourceFilter}
              onChange={(e) => { setSourceFilter(e.target.value as SourceFilter); setPageIndex(0) }}
              style={s.select}
              aria-label="Filter by source"
            >
              <option value="">Live and past</option>
              <option value="live">Live only</option>
              <option value="archived">Past only</option>
            </select>
          </div>
          <div style={s.filterGroup}>
            <label style={s.filterLabel}>Started by</label>
            <select
              value={startedBy}
              onChange={(e) => { setStartedBy(e.target.value as StartedByFilter); setPageIndex(0) }}
              style={s.select}
              aria-label="Filter by who started the run"
            >
              <option value="">Anyone</option>
              <option value="people">People</option>
              <option value="schedule">Schedules</option>
            </select>
          </div>
          <div style={s.filterGroup}>
            <label style={s.filterLabel}>Agent</label>
            <input
              type="text"
              placeholder="Agent name…"
              value={filters.agentRef}
              onChange={(e) => handleFilterChange('agentRef', e.target.value)}
              style={s.textInput}
              aria-label="Filter by agent"
            />
          </div>
          <button
            type="button"
            style={{ ...s.applyBtn, opacity: loading ? 0.5 : 1 }}
            disabled={loading}
            onClick={handleApply}
            aria-label="Apply filters"
          >
            <Icon icon={ICON.search} size={12} ariaHidden style={{ marginRight: 4 }} /> Apply
          </button>
          <button
            type="button"
            style={s.resetBtn}
            onClick={handleReset}
            aria-label="Reset filters"
          >
            Reset
          </button>
        </div>
      )}

      {/* Results summary */}
      <div style={s.summary}>
        <span style={s.summaryText}>
          {total} run{total !== 1 ? 's' : ''} found
          {filtered ? ' (filtered)' : ''}
        </span>
        <span style={s.summaryText}>
          {lastSynced ? `Last synced ${formatAge(lastSynced)} ago` : '• Idle'}
        </span>
        <span style={s.summaryMuted}>
          Sorted by <span style={s.sortPill}>{sortKey}</span> {sortDir === 'desc' ? '↓' : '↑'}
        </span>
      </div>

      {/* Mobile card list or desktop table */}
      {loading && sorted.length === 0 ? (
        <div style={s.loading}>Loading historical runs…</div>
      ) : isPhone ? (
        sorted.length === 0 ? (
          <div style={s.emptyCard}>
            {filtered ? 'No runs match your filters.' : 'No runs found.'}
          </div>
        ) : (
          <div style={s.cardList} role="list" aria-label="Runs">
            {tree.map(({ run, children }) => {
              const key = `${run.namespace}/${run.name}`
              const open = expanded.has(key)
              const card = (r: RunRow, nested: boolean) => (
                <RunMobileCard
                  key={`${r.namespace}/${r.name}`}
                  run={r}
                  nested={nested}
                  showNamespace={manyNamespaces}
                  onClick={() => onNavigateToRun(r.name, r.namespace, r.source)}
                  subRuns={!nested && children.length > 0
                    ? { count: children.length, open, onToggle: () => toggleExpanded(key) }
                    : undefined}
                />
              )
              return [card(run, false), ...(open ? children.map((c) => card(c, true)) : [])]
            })}
          </div>
        )
      ) : (
        <div style={s.tableContainer}>
          <ScrollTable ariaLabel="Runs">
            <table style={s.table} role="table">
              <thead>
                <tr>
                  {renderHeader('request', 'Request', s.th, s.sortBtn)}
                  {renderHeader('agent', 'Agent', s.th, s.sortBtn)}
                  {renderHeader('status', 'Status', s.th, s.sortBtn)}
                  {renderHeader('started', 'Started', s.th, s.sortBtn)}
                  {renderHeader('duration', 'Duration', s.th, s.sortBtn)}
                  {renderHeader('cost', 'Cost', { ...s.th, textAlign: 'right' }, s.sortBtn)}
                </tr>
              </thead>
              <tbody>
                {sorted.length === 0 && (
                  <tr>
                    <td colSpan={6} style={s.empty}>
                      {filtered ? 'No runs match your filters.' : 'No runs found.'}
                    </td>
                  </tr>
                )}
                {tree.map(({ run, children }) => {
                  const key = `${run.namespace}/${run.name}`
                  const open = expanded.has(key)
                  const row = (r: RunRow, nested: boolean) => (
                    <RunHistoryRow
                      key={`${r.namespace}/${r.name}`}
                      run={r}
                      nested={nested}
                      showNamespace={manyNamespaces}
                      onClick={() => onNavigateToRun(r.name, r.namespace, r.source)}
                      subRuns={!nested && children.length > 0
                        ? { count: children.length, open, onToggle: () => toggleExpanded(key) }
                        : undefined}
                    />
                  )
                  return [row(run, false), ...(open ? children.map((c) => row(c, true)) : [])]
                })}
              </tbody>
            </table>
          </ScrollTable>
        </div>
      )}

      {/* Pagination */}
      {total > 0 && (
        <div style={s.pagination}>
          <div style={s.pageSize}>
            <label>Rows per page:</label>
            <select
              value={pageSize}
              onChange={(e) => { setPageSize(Number(e.target.value)); setPageIndex(0) }}
              style={isPhone ? { ...s.selectSmall, minHeight: 44, padding: '6px 10px' } : s.selectSmall}
              aria-label="Rows per page"
            >
              {PAGE_SIZES.map((sz) => (
                <option key={sz} value={sz}>{sz}</option>
              ))}
            </select>
          </div>
          <div style={s.pageInfo} aria-live="polite">
            {currentPage} of {totalPages}
          </div>
          <div style={s.pageControls}>
            <button
              style={{ ...s.pageBtn, ...(isPhone ? s.pageBtnPhone : {}), opacity: currentPage <= 1 ? 0.4 : 1 }}
              disabled={currentPage <= 1 || loading}
              onClick={() => setPageIndex((i) => Math.max(0, i - 1))}
              aria-label="Previous page"
            >
              <Icon icon={ICON.chevronRight} size={12} ariaHidden style={{ transform: 'rotate(180deg)' }} />
            </button>
            <button
              style={{ ...s.pageBtn, ...(isPhone ? s.pageBtnPhone : {}), opacity: currentPage >= totalPages ? 0.4 : 1 }}
              disabled={currentPage >= totalPages || loading}
              onClick={() => setPageIndex((i) => i + 1)}
              aria-label="Next page"
            >
              <Icon icon={ICON.chevronRight} size={12} ariaHidden />
            </button>
          </div>
        </div>
      )}
      </>)}
    </div>
  )

  // Render a sortable header button. Inlined as a closure so it captures sort state.
  function renderHeader(label: string, accessibleName: string, thStyle: React.CSSProperties, btnStyle: React.CSSProperties) {
    const key = label.toLowerCase() as SortKey
    const active = sortKey === key
    const ariaSort = !active ? 'none' : sortDir === 'asc' ? 'ascending' : 'descending'
    return (
      <th key={key} style={thStyle}>
        <button
          type="button"
          style={{
            ...btnStyle,
            ...(active ? { color: 'var(--ds-accent)', fontWeight: 700 } : {}),
            cursor: 'pointer',
            border: 'none',
            background: 'transparent',
            padding: 0,
            fontSize: thStyle.fontSize,
          }}
          onClick={() => toggleSort(key)}
          aria-sort={ariaSort}
          aria-label={`Sort by ${accessibleName}`}
        >
          {accessibleName}
          {active && <span style={{ marginLeft: 4 }}>{sortDir === 'desc' ? '↓' : '↑'}</span>}
        </button>
      </th>
    )
  }
}

function elapsedMs(run: RunRow): number {
  if (!run.startTime) return 0
  const end = run.completionTime ? new Date(run.completionTime).getTime() : Date.now()
  return end - new Date(run.startTime).getTime()
}

interface RowProps {
  run: RunRow
  onClick: () => void
  /** A sub-run, shown under the run that spawned it. */
  nested: boolean
  showNamespace: boolean
  subRuns?: { count: number; open: boolean; onToggle: () => void }
}

function RunHistoryRow({ run, onClick, nested, showNamespace, subRuns }: RowProps) {
  const channel = parseRunInput(run.input ?? '').channel
  const title = runTitle(run.input, run.name)
  return (
    <tr style={s.row}>
      <td style={{ ...s.td, ...s.requestCell, paddingLeft: nested ? 36 : 12 }}>
        <button type="button" style={s.rowLink} onClick={onClick} aria-label={`View run ${run.name}`} title={title}>
          {title}
        </button>
        <div style={s.rowMeta}>
          {title !== run.name && <span style={s.runName}>{run.name}</span>}
          {channel && <span style={s.tag}>{channelLabel(channel)}</span>}
          {run.trigger === 'schedule' && <span style={s.tag}>Scheduled</span>}
          {run.source === 'archived' && <span style={s.tag}>Past</span>}
          {showNamespace && <span style={s.tag}>{run.namespace}</span>}
          {subRuns && (
            <button type="button" style={s.subRunBtn} aria-expanded={subRuns.open} onClick={subRuns.onToggle}>
              <Icon icon={ICON.chevronRight} size={10} ariaHidden style={subRuns.open ? { transform: 'rotate(90deg)' } : undefined} />
              {subRuns.count} sub-run{subRuns.count === 1 ? '' : 's'}
            </button>
          )}
        </div>
      </td>
      <td style={{ ...s.td, whiteSpace: 'nowrap' }}>{run.agentRef || '—'}</td>
      <td style={{ ...s.td, whiteSpace: 'nowrap' }}>
        <StatusBadge phase={run.phase} />
      </td>
      <td style={{ ...s.td, whiteSpace: 'nowrap' }} title={run.startTime ? new Date(run.startTime).toLocaleString() : undefined}>
        {timeAgo(run.startTime) || '—'}
      </td>
      <td style={{ ...s.td, whiteSpace: 'nowrap' }}>{duration(run.startTime, run.completionTime) || '—'}</td>
      <td style={{ ...s.td, textAlign: 'right', whiteSpace: 'nowrap' }}>
        <span style={s.cost}>{run.spendUSD ? `$${run.spendUSD}` : '—'}</span>
      </td>
    </tr>
  )
}

function RunMobileCard({ run, onClick, nested, showNamespace, subRuns }: RowProps) {
  const channel = parseRunInput(run.input ?? '').channel
  const title = runTitle(run.input, run.name)
  const metaParts = [
    run.agentRef || '—',
    timeAgo(run.startTime),
    duration(run.startTime, run.completionTime),
    run.spendUSD ? `$${run.spendUSD}` : '',
  ].filter(Boolean)
  const hasTags = Boolean(channel || run.trigger === 'schedule' || run.source === 'archived' || showNamespace)
  return (
    <div role="listitem" style={nested ? { ...s.mobileCard, ...s.mobileCardNested } : s.mobileCard}>
      <button type="button" style={s.mobileCardMain} onClick={onClick} aria-label={`View run ${run.name}`}>
        <div style={s.mobileCardTop}>
          <span style={s.mobileCardTitle}>{title}</span>
          <span style={{ flexShrink: 0 }}>
            <StatusBadge phase={run.phase} />
          </span>
        </div>
        <div style={s.mobileCardMeta}>
          {metaParts.join(' · ')}
        </div>
        {hasTags && (
          <div style={s.mobileCardTags}>
            {channel && <span style={s.tag}>{channelLabel(channel)}</span>}
            {run.trigger === 'schedule' && <span style={s.tag}>Scheduled</span>}
            {run.source === 'archived' && <span style={s.tag}>Past</span>}
            {showNamespace && <span style={s.tag}>{run.namespace}</span>}
          </div>
        )}
      </button>
      {subRuns && (
        <div style={s.mobileCardFooter}>
          <button
            type="button"
            style={s.mobileSubRunBtn}
            aria-expanded={subRuns.open}
            onClick={subRuns.onToggle}
          >
            <Icon icon={ICON.chevronRight} size={12} ariaHidden style={subRuns.open ? { transform: 'rotate(90deg)' } : undefined} />
            <span>{subRuns.count} sub-run{subRuns.count === 1 ? '' : 's'}</span>
          </button>
        </div>
      )}
    </div>
  )
}

function formatAge(d: Date): string {
  const secs = Math.max(0, Math.round((Date.now() - d.getTime()) / 1000))
  if (secs < 60) return `${secs}s`
  if (secs < 3600) return `${Math.round(secs / 60)}m`
  return `${Math.round(secs / 3600)}h`
}

const s: Record<string, React.CSSProperties> = {
  root: {
    flex: 1,
    overflowY: 'auto',
    padding: `0 ${DESIGN.space.xl}px ${DESIGN.space.xl}px`,
    display: 'flex',
    flexDirection: 'column',
    gap: DESIGN.space.lg,
  },
  rootPhone: {
    padding: '0 12px 24px',
    gap: 12,
  },
  mobileFilterCard: {
    display: 'flex',
    flexDirection: 'column',
    gap: 10,
    background: ds.surface,
    border: `1px solid var(--ds-border)`,
    borderRadius: DESIGN.radii.lg,
    padding: 10,
    boxShadow: 'var(--ds-card-shadow)',
  },
  mobileSearchRow: {
    display: 'flex',
    alignItems: 'center',
    gap: 8,
    minWidth: 0,
  },
  mobileSearchInput: {
    flex: 1,
    width: '100%',
    minWidth: 0,
    minHeight: 44,
    fontSize: 16,
    padding: '8px 10px',
  },
  mobileFilterToggle: {
    flexShrink: 0,
    minHeight: 44,
    padding: '0 12px',
    borderRadius: DESIGN.radii.sm,
    border: `1px solid var(--ds-border)`,
    background: 'var(--ds-bg)',
    color: 'var(--ds-text-primary)',
    fontSize: 13,
    fontWeight: 500,
    cursor: 'pointer',
    whiteSpace: 'nowrap',
  },
  mobileFilterToggleActive: {
    borderColor: 'var(--ds-accent)',
    color: 'var(--ds-accent)',
  },
  mobileFilterPanel: {
    display: 'flex',
    flexDirection: 'column',
    gap: 10,
    paddingTop: 8,
    borderTop: `1px solid var(--ds-border)`,
  },
  mobileFilterGrid: {
    display: 'grid',
    gridTemplateColumns: 'repeat(2, minmax(0, 1fr))',
    gap: 8,
  },
  mobileFilterGroup: {
    display: 'flex',
    flexDirection: 'column',
    gap: 4,
    minWidth: 0,
  },
  mobileField: {
    width: '100%',
    minWidth: 0,
    minHeight: 44,
    fontSize: 16,
    padding: '8px 10px',
  },
  mobileFilterActions: {
    display: 'flex',
    gap: 8,
  },
  mobileActionBtn: {
    flex: 1,
    height: 44,
    minHeight: 44,
    justifyContent: 'center',
    fontSize: 13,
  },
  cardList: {
    display: 'flex',
    flexDirection: 'column',
    gap: 8,
  },
  mobileCard: {
    background: 'var(--ds-surface)',
    border: `1px solid var(--ds-border)`,
    borderRadius: DESIGN.radii.lg,
    boxShadow: 'var(--ds-card-shadow)',
    overflow: 'hidden',
  },
  mobileCardNested: {
    marginLeft: 14,
    borderLeft: '2px solid var(--ds-accent)',
  },
  mobileCardMain: {
    display: 'flex',
    flexDirection: 'column',
    gap: 6,
    width: '100%',
    minHeight: 44,
    padding: '12px',
    background: 'none',
    border: 'none',
    color: 'inherit',
    textAlign: 'left',
    cursor: 'pointer',
    fontFamily: DESIGN.font.family,
  },
  mobileCardTop: {
    display: 'flex',
    alignItems: 'flex-start',
    justifyContent: 'space-between',
    gap: 8,
    minWidth: 0,
  },
  mobileCardTitle: {
    fontSize: 14,
    fontWeight: 600,
    color: 'var(--ds-text-primary)',
    lineHeight: 1.35,
    display: '-webkit-box',
    WebkitLineClamp: 2,
    WebkitBoxOrient: 'vertical',
    overflow: 'hidden',
    overflowWrap: 'anywhere',
    minWidth: 0,
    flex: 1,
  },
  mobileCardMeta: {
    fontSize: 12,
    color: 'var(--ds-text-secondary)',
    fontVariantNumeric: 'tabular-nums',
    overflowWrap: 'anywhere',
  },
  mobileCardTags: {
    display: 'flex',
    flexWrap: 'wrap',
    gap: 6,
    marginTop: 2,
  },
  mobileCardFooter: {
    borderTop: `1px solid var(--ds-border-light)`,
    padding: '0 8px',
  },
  mobileSubRunBtn: {
    display: 'inline-flex',
    alignItems: 'center',
    gap: 6,
    minHeight: 44,
    padding: '0 4px',
    background: 'none',
    border: 'none',
    color: 'var(--ds-accent)',
    fontSize: 12,
    fontWeight: 500,
    cursor: 'pointer',
  },
  emptyCard: {
    background: 'var(--ds-surface)',
    border: `1px solid var(--ds-border)`,
    borderRadius: DESIGN.radii.lg,
    padding: 24,
    textAlign: 'center',
    color: 'var(--ds-text-muted)',
    fontSize: 13,
  },
  filterBar: {
    display: 'flex',
    alignItems: 'flex-end',
    gap: DESIGN.space.md,
    flexWrap: 'wrap',
    background: ds.surface,
    border: `1px solid var(--ds-border)`,
    borderRadius: DESIGN.radii.lg,
    padding: DESIGN.space.md,
    boxShadow: 'var(--ds-card-shadow)',
  },
  filterGroup: {
    display: 'flex',
    flexDirection: 'column',
    gap: 4,
    minWidth: 140,
  },
  filterLabel: {
    fontSize: 10,
    fontWeight: 600,
    color: 'var(--ds-text-secondary)',
    textTransform: 'uppercase',
    letterSpacing: '0.06em',
  },
  searchInput: {
    padding: '6px 8px',
    background: 'var(--ds-bg)',
    border: `1px solid var(--ds-border)`,
    borderRadius: DESIGN.radii.sm,
    color: 'var(--ds-text-primary)',
    fontSize: 13,
    fontFamily: DESIGN.font.mono,
    width: 180,
    outline: 'none',
    transitionProperty: 'border-color',
    transitionDuration: '0.15s',
    transitionTimingFunction: 'ease',
  },
  textInput: {
    padding: '6px 8px',
    background: 'var(--ds-bg)',
    border: `1px solid var(--ds-border)`,
    borderRadius: DESIGN.radii.sm,
    color: 'var(--ds-text-primary)',
    fontSize: 13,
    width: 160,
    outline: 'none',
    boxSizing: 'border-box' as const,
  },
  select: {
    padding: '6px 8px',
    background: 'var(--ds-surface)',
    border: `1px solid var(--ds-border)`,
    borderRadius: DESIGN.radii.sm,
    color: 'var(--ds-text-primary)',
    fontSize: 13,
    outline: 'none',
    cursor: 'pointer',
  },
  selectSmall: {
    padding: '2px 6px',
    background: 'var(--ds-surface)',
    border: `1px solid var(--ds-border)`,
    borderRadius: DESIGN.radii.sm,
    color: 'var(--ds-text-primary)',
    fontSize: 12,
    outline: 'none',
    cursor: 'pointer',
  },
  applyBtn: {
    padding: '6px 14px',
    background: 'var(--ds-accent)',
    color: '#fff',
    border: 'none',
    borderRadius: DESIGN.radii.sm,
    fontSize: 12,
    fontWeight: 500,
    cursor: 'pointer',
    display: 'inline-flex',
    alignItems: 'center',
    gap: 4,
    height: 32,
  },
  resetBtn: {
    padding: '6px 12px',
    background: 'transparent',
    color: 'var(--ds-text-secondary)',
    border: `1px solid var(--ds-border)`,
    borderRadius: DESIGN.radii.sm,
    fontSize: 12,
    fontWeight: 500,
    cursor: 'pointer',
    height: 32,
  },
  summary: {
    display: 'flex',
    justifyContent: 'space-between',
    alignItems: 'center',
    flexWrap: 'wrap',
    gap: 12,
  },
  summaryText: {
    fontSize: 12,
    color: 'var(--ds-text-secondary)',
  },
  summaryMuted: {
    fontSize: 11,
    color: 'var(--ds-text-muted)',
    fontVariantNumeric: 'tabular-nums',
  },
  sortPill: {
    fontSize: 11,
    fontWeight: 600,
    color: 'var(--ds-text-primary)',
    fontFamily: DESIGN.font.mono,
    background: 'rgba(148,163,184,.1)',
    padding: '2px 8px',
    borderRadius: DESIGN.radii.full,
  },
  loading: {
    padding: DESIGN.space.xl,
    color: 'var(--ds-text-muted)',
    fontSize: 13,
  },
  tableContainer: {
    background: 'var(--ds-surface)',
    border: `1px solid var(--ds-border)`,
    borderRadius: DESIGN.radii.lg,
    // Scrollable surface so the wide history table 
    // is reachable at narrow viewports instead of being clipped.
    overflow: 'auto',
    // The page scrolls; the table takes the height its rows need.
    flexShrink: 0,
    boxShadow: 'var(--ds-card-shadow)',
  },
  table: {
    width: '100%',
    minWidth: 'min-content',
    borderCollapse: 'collapse',
    fontSize: 12,
  },
  th: {
    background: 'rgba(148,163,184,.05)',
    color: 'var(--ds-text-secondary)',
    fontWeight: 600,
    textTransform: 'uppercase',
    letterSpacing: '0.06em',
    fontSize: 10,
    padding: '8px 12px',
    textAlign: 'left',
    whiteSpace: 'nowrap',
    borderBottom: `1px solid var(--ds-border)`,
  },
  sortBtn: {
    color: 'inherit',
    fontFamily: DESIGN.font.family,
    fontSize: 10,
  },
  td: {
    padding: '8px 12px',
    borderBottom: `1px solid var(--ds-border-light)`,
    color: 'var(--ds-text-primary)',
    fontVariantNumeric: 'tabular-nums',
  },
  code: {
    fontFamily: DESIGN.font.mono,
    fontSize: 11,
    color: 'var(--ds-text-secondary)',
    background: 'rgba(148,163,184,.08)',
    padding: '1px 5px',
    borderRadius: 3,
  },
  row: {
    transitionProperty: 'background-color',
    transitionDuration: '0.12s',
  },
  requestCell: { width: '100%', minWidth: 220, maxWidth: 0 },
  rowLink: {
    display: 'block', width: '100%', background: 'none', border: 'none', color: 'var(--ds-text-primary)',
    fontSize: 13, fontWeight: 500, padding: 0, cursor: 'pointer', textAlign: 'left',
    overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap',
  },
  rowMeta: { display: 'flex', alignItems: 'center', gap: 8, marginTop: 2, minWidth: 0 },
  runName: {
    fontFamily: DESIGN.font.mono, fontSize: 10, color: 'var(--ds-text-muted)',
    overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap',
  },
  tag: { fontSize: 10, color: 'var(--ds-text-secondary)', background: 'rgba(148,163,184,.12)', padding: '1px 6px', borderRadius: DESIGN.radii.full, whiteSpace: 'nowrap' },
  subRunBtn: {
    display: 'inline-flex', alignItems: 'center', gap: 3, background: 'none', border: 'none', padding: 0,
    color: 'var(--ds-accent)', fontSize: 11, cursor: 'pointer', whiteSpace: 'nowrap',
  },
  cost: {
    fontSize: 12,
    fontVariantNumeric: 'tabular-nums',
    color: 'var(--ds-text-secondary)',
  },
  empty: {
    textAlign: 'center' as const,
    padding: DESIGN.space.xl,
    color: 'var(--ds-text-muted)',
    fontSize: 13,
  },
  emptyTitle: {
    fontSize: 16,
    fontWeight: 500,
    color: 'var(--ds-text-secondary)',
    margin: `${DESIGN.space.md}px 0 4px`,
  },
  emptyBody: {
    fontSize: 13,
    color: 'var(--ds-text-muted)',
    lineHeight: 1.5,
    maxWidth: 480,
    textAlign: 'center' as const,
  },
  note: {
    padding: '8px 12px',
    fontSize: 13,
    color: 'var(--ds-text-secondary)',
    background: 'var(--ds-surface)',
    border: '1px solid var(--ds-border)',
    borderRadius: DESIGN.radii.md,
  },
  retryBtn: {
    marginTop: DESIGN.space.md,
    padding: '6px 14px',
    background: 'var(--ds-accent)',
    color: '#fff',
    border: 'none',
    borderRadius: DESIGN.radii.sm,
    fontSize: 12,
    fontWeight: 500,
    cursor: 'pointer',
    display: 'inline-flex',
    alignItems: 'center',
    gap: 4,
  },
  pagination: {
    display: 'flex',
    alignItems: 'center',
    justifyContent: 'space-between',
    flexWrap: 'wrap',
    gap: DESIGN.space.md,
  },
  pageSize: {
    display: 'flex',
    alignItems: 'center',
    gap: 6,
  },
  pageInfo: {
    fontSize: 12,
    color: 'var(--ds-text-secondary)',
    fontVariantNumeric: 'tabular-nums',
  },
  pageControls: {
    display: 'flex',
    gap: 4,
  },
  pageBtn: {
    width: 28,
    height: 28,
    borderRadius: DESIGN.radii.sm,
    border: `1px solid var(--ds-border)`,
    background: 'var(--ds-surface)',
    color: 'var(--ds-text-primary)',
    cursor: 'pointer',
    display: 'inline-flex',
    alignItems: 'center',
    justifyContent: 'center',
    padding: 0,
    transitionProperty: 'background-color, border-color',
    transitionDuration: '0.15s',
  },
  pageBtnPhone: {
    width: 44,
    height: 44,
    minWidth: 44,
    minHeight: 44,
  },
}

