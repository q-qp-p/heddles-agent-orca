import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { MemoryRouter } from 'react-router'
import type { Fleet } from '../api/fleet'
import type { ScheduleSummary } from '../api/schedules'
import type {
  AgentRunDetail,
  CostData,
  RoutingBenchmark,
  RoutingDecisionInfo,
  RoutingRecommendation,
  RunHistoryDetail,
  SystemStatus,
  TraceEntry,
} from '../api/sse'

const mockListRunPage = vi.fn()
const mockGetRun = vi.fn()
const mockGetRunHistoryDetail = vi.fn()
const mockGetCosts = vi.fn()
const mockGetSystemStatus = vi.fn()
const mockListRoutingRecommendations = vi.fn()
const mockListRoutingBenchmarks = vi.fn()

vi.mock('../api/sse', async () => {
  const actual = await vi.importActual<typeof import('../api/sse')>('../api/sse')
  return {
    ...actual,
    listRunPage: (...args: unknown[]) => mockListRunPage(...args),
    getRun: (...args: unknown[]) => mockGetRun(...args),
    getRunHistoryDetail: (...args: unknown[]) => mockGetRunHistoryDetail(...args),
    getCosts: (...args: unknown[]) => mockGetCosts(...args),
    getSystemStatus: (...args: unknown[]) => mockGetSystemStatus(...args),
    listRoutingRecommendations: (...args: unknown[]) => mockListRoutingRecommendations(...args),
    listRoutingBenchmarks: (...args: unknown[]) => mockListRoutingBenchmarks(...args),
    getRunFeedback: vi.fn(() => Promise.resolve([])),
    subscribeToRunStream: vi.fn(() => () => {}),
  }
})

const mockListBoards = vi.fn()
vi.mock('../api/boards', () => ({
  listBoards: (...args: unknown[]) => mockListBoards(...args),
}))

const mockGetFleet = vi.fn()
const mockGetMe = vi.fn()
vi.mock('../api/fleet', () => ({
  getFleet: (...args: unknown[]) => mockGetFleet(...args),
  getMe: () => mockGetMe(),
}))

const mockListSchedules = vi.fn()
const mockListScheduleRuns = vi.fn()
vi.mock('../api/schedules', async () => {
  const actual = await vi.importActual<typeof import('../api/schedules')>('../api/schedules')
  return {
    ...actual,
    listSchedules: (...args: unknown[]) => mockListSchedules(...args),
    listScheduleRuns: (...args: unknown[]) => mockListScheduleRuns(...args),
  }
})

import { NamespaceProvider } from '../lib/namespace'
import { RunsView } from './RunsView'
import { RunView } from './RunView'
import { RunHistoryDetailView } from './RunHistoryDetailView'
import { TraceAccordion } from './TraceAccordion'
import { RouterAccordion } from './RouterAccordion'
import { FleetView } from './FleetView'
import { SystemStatusPage } from './SystemStatusPage'
import { CostDashboard } from './CostDashboard'
import { RoutingInsightsView } from './RoutingInsightsView'
import { FrontierChart } from './FrontierChart'
import { SchedulesView } from './SchedulesView'

function mockViewportWidth(width: number) {
  Object.defineProperty(window, 'matchMedia', {
    value: (query: string) => {
      const m = /\(max-width:\s*(\d+)px\)/.exec(query)
      const matches = m ? width <= Number(m[1]) : false
      return {
        matches,
        media: query,
        addEventListener: () => {},
        removeEventListener: () => {},
        addListener: () => {},
        removeListener: () => {},
        dispatchEvent: () => false,
      }
    },
    configurable: true,
    writable: true,
  })
}

const originalMatchMedia = window.matchMedia

beforeEach(() => {
  vi.clearAllMocks()
  mockViewportWidth(390)
  mockGetMe.mockResolvedValue({
    userId: 'ada',
    groups: ['platform'],
    tenant: { id: 'tnt_alpha', name: 'alpha' },
    workspaces: [{ name: 'team-a', namespace: 'team-a', primary: true }],
    roles: ['viewer', 'runner', 'builder', 'approver', 'operator', 'admin'],
  })
  mockListBoards.mockResolvedValue([])
  mockListSchedules.mockResolvedValue([])
  mockListScheduleRuns.mockResolvedValue({ runs: [], nextBefore: '' })
})

afterEach(() => {
  Object.defineProperty(window, 'matchMedia', {
    value: originalMatchMedia,
    configurable: true,
    writable: true,
  })
})

describe('PR 3 mobile monitoring & data views (390px phone)', () => {
  it('RunsView collapses filters to [Search] [Filters] and renders mobile cards with sub-runs', async () => {
    const liveRows = [
      {
        name: 'run-parent',
        namespace: 'team-a',
        agentRef: 'ops-investigator',
        phase: 'Running',
        input: 'Investigate checkout API latency across EU replicas',
        spendUSD: '0.12',
        restartCount: 0,
        startTime: '2026-12-25T12:00:00Z',
      },
      {
        name: 'run-child-1',
        namespace: 'team-a',
        agentRef: 'db-profiler',
        phase: 'Succeeded',
        input: 'Profile slow queries',
        spendUSD: '0.03',
        restartCount: 0,
        parentRunRef: 'run-parent',
        startTime: '2026-12-25T12:01:00Z',
        completionTime: '2026-12-25T12:01:18Z',
      },
    ].map((r) => ({ ...r, source: 'live' }))
    mockListRunPage.mockResolvedValue({
      historyConfigured: true,
      runs: [
        ...liveRows,
        {
          name: 'run-old',
          source: 'archived',
          namespace: 'team-a',
          agentRef: 'triage-agent',
          phase: 'Failed',
          input: 'Analyze overnight alert storm',
          spendUSD: '0.45',
          restartCount: 1,
          startTime: '2026-12-24T10:00:00Z',
          completionTime: '2026-12-24T10:02:00Z',
        },
      ],
      total: 3,
      limit: 10,
      offset: 0,
    })

    const onOpen = vi.fn()
    render(<RunsView onNavigateToRun={onOpen} />)

    // Cards rendered instead of 6-column table
    const list = await screen.findByRole('list', { name: 'Runs' })
    expect(screen.queryByRole('table')).not.toBeInTheDocument()
    expect(within(list).getByRole('button', { name: 'View run run-parent' })).toBeInTheDocument()
    expect(within(list).getByRole('button', { name: 'View run run-old' })).toBeInTheDocument()

    // Filters collapsed by default
    const filterToggle = screen.getByRole('button', { name: 'Filters' })
    expect(filterToggle).toHaveAttribute('aria-expanded', 'false')
    expect(screen.queryByLabelText('Filter by status')).not.toBeInTheDocument()

    // Expand filters, pick a status, verify count badge
    await userEvent.click(filterToggle)
    expect(filterToggle).toHaveAttribute('aria-expanded', 'true')
    await userEvent.selectOptions(screen.getByLabelText('Filter by status'), 'Running')
    expect(screen.getByRole('button', { name: 'Filters (1)' })).toBeInTheDocument()

    // Reset filters restores all runs and clears badge
    await userEvent.click(screen.getByRole('button', { name: 'Reset filters' }))
    expect(screen.getByRole('button', { name: 'Filters' })).toBeInTheDocument()

    // Sub-run disclosure works on mobile card
    await userEvent.click(screen.getByRole('button', { name: /1 sub-run/i }))
    expect(screen.getByRole('button', { name: 'View run run-child-1' })).toBeInTheDocument()

    // Tapping a card navigates with right source
    await userEvent.click(screen.getByRole('button', { name: 'View run run-old' }))
    expect(onOpen).toHaveBeenCalledWith('run-old', 'team-a', 'archived')
  })

  it('RunView collapses related Boards on phone and scrolls wide markdown output tables', async () => {
    const detail: AgentRunDetail = {
      name: 'run-42',
      namespace: 'team-a',
      agentRef: 'ops-investigator',
      input: 'Check EU pods',
      phase: 'Succeeded',
      output: '| Service | Region | P95 Latency | Error Rate | Pod Revision |\n|---|---|---|---|---|\n| checkout-api | eu-west-1 | 842ms | 4.2% | rev-20261225-a |',
      spendUSD: '0.18',
      restartCount: 0,
      startTime: '2026-12-25T12:00:00Z',
      completionTime: '2026-12-25T12:00:32Z',
      routingDecisions: [
        { model: 'claude-sonnet-4-5', provider: 'anthropic', strategy: 'adaptive', reason: 'stage:investigate', confidence: '0.92' },
      ],
    }
    mockGetRun.mockResolvedValue(detail)
    mockListBoards.mockResolvedValue([{ id: 'brd-9', namespace: 'team-a', topic: 'Latency triage', status: 'open' }])

    const { container } = render(
      <MemoryRouter>
        <RunView runId="run-42" namespace="team-a" />
      </MemoryRouter>,
    )

    // Boards are behind a collapsible toggle on phone
    const boardsBtn = await screen.findByRole('button', { name: /Boards \(1\)/i })
    expect(boardsBtn).toHaveAttribute('aria-expanded', 'false')
    expect(screen.queryByRole('link', { name: 'Latency triage (open)' })).not.toBeInTheDocument()
    await userEvent.click(boardsBtn)
    expect(screen.getByRole('link', { name: 'Latency triage (open)' })).toBeInTheDocument()

    // Wide markdown table is wrapped in .ao-md-table-wrap
    expect(container.querySelector('.ao-md-table-wrap table')).not.toBeNull()

    // Tab bar is scrollable via ao-scroll-x
    expect(screen.getByRole('tablist').className).toContain('ao-scroll-x')
  })

  it('RunHistoryDetailView uses collapsible meta, DefinitionList details, and scrollable tabs on phone', async () => {
    const detail: RunHistoryDetail = {
      name: 'run-archive-19',
      namespace: 'team-a',
      agentRef: 'ops-investigator',
      input: 'Summarize cluster cost anomalies',
      output: '| Namespace | Daily Spend | Delta |\n|---|---|---|\n| payments-prod | $42.10 | +38% |',
      phase: 'Succeeded',
      spendUSD: '0.0912',
      restartCount: 0,
      startTime: '2026-12-24T09:00:00Z',
      completionTime: '2026-12-24T09:00:18Z',
      podName: 'agent-ops-investigator-xyz123',
      resolvedModel: 'claude-sonnet-4-5',
      routingDecisions: [
        { model: 'claude-sonnet-4-5', provider: 'anthropic', strategy: 'hybrid', reason: 'high-complexity', confidence: '0.88' },
      ],
      traceEntries: [],
    }
    mockGetRunHistoryDetail.mockResolvedValue(detail)

    const { container } = render(<RunHistoryDetailView runId="run-archive-19" namespace="team-a" onBack={vi.fn()} />)

    const metaToggle = await screen.findByRole('button', { name: /Run summary & metadata/i })
    expect(metaToggle).toHaveAttribute('aria-expanded', 'false')
    await userEvent.click(metaToggle)
    expect(metaToggle).toHaveAttribute('aria-expanded', 'true')

    // Details panel uses <dl> DefinitionList stacked on phone
    const dl = container.querySelector('dl')
    expect(dl).not.toBeNull()
    expect(dl?.style.gridTemplateColumns).toBe('1fr')

    // Tabs have ao-scroll-x class
    expect(screen.getByRole('tablist', { name: 'Run detail tabs' }).className).toContain('ao-scroll-x')
  })

  it('TraceAccordion uses DefinitionList for routing details and .ao-md-table-wrap for markdown tables', async () => {
    const entries: TraceEntry[] = [
      {
        id: 1,
        ts: '2026-12-25T12:00:01.000Z',
        event: {
          type: 'modelSelected',
          model: 'claude-sonnet-4-5',
          provider: 'anthropic',
          strategy: 'adaptive',
          reason: 'complex debugging',
          confidence: 0.91,
        },
      },
      {
        id: 2,
        ts: '2026-12-25T12:00:03.000Z',
        event: {
          type: 'toolResult',
          name: 'metrics_query',
          result: '| Pod | CPU | Memory |\n|---|---|---|\n| api-0 | 92% | 1.8Gi |',
        },
      },
    ]

    const { container } = render(<TraceAccordion entries={entries} markdown={true} />)
    await userEvent.click(screen.getByRole('button', { name: /Execution Trace/i }))

    const details = screen.getByTestId('routing-details')
    const dl = details.querySelector('dl')
    expect(dl).not.toBeNull()
    expect(dl?.style.gridTemplateColumns).toBe('1fr')

    // Markdown table inside tool_result is wrapped in .ao-md-table-wrap
    expect(container.querySelector('.ao-md-table-wrap table')).not.toBeNull()
  })

  it('RouterAccordion stacks rows vertically on phone and keeps 3-column grid on desktop', async () => {
    const decisions: RoutingDecisionInfo[] = [
      { model: 'gpt-4o-mini', provider: 'openai', strategy: 'hybrid', reason: 'configured provider', confidence: '0.50' },
      { model: 'claude-sonnet-4-5', provider: 'anthropic', strategy: 'hybrid', reason: 'stage:code', confidence: '0.94' },
    ]

    const { unmount } = render(<RouterAccordion decisions={decisions} />)
    await userEvent.click(screen.getByRole('button', { name: /Model Router/i }))
    const phoneRow = screen.getByText('stage:code').parentElement!
    expect(phoneRow.style.display).toBe('flex')
    expect(phoneRow.style.flexDirection).toBe('column')
    unmount()

    mockViewportWidth(1280)
    render(<RouterAccordion decisions={decisions} />)
    await userEvent.click(screen.getByRole('button', { name: /Model Router/i }))
    const desktopRow = screen.getByText('stage:code').parentElement!
    expect(desktopRow.style.display).toBe('grid')
    expect(desktopRow.style.gridTemplateColumns).toBe('1fr 100px 1fr')
  })

  it('FleetView collapses filters and renders mobile cards on phone', async () => {
    const fleet: Fleet = {
      window: '24h',
      since: '2026-12-24T12:00:00Z',
      tenantSpendUSD: 4.2,
      tenantBudgetUSD: 20,
      agents: [
        {
          name: 'ops-investigator',
          namespace: 'team-a',
          maintainer: 'Platform',
          published: true,
          owner: 'git',
          health: { status: 'degraded', reason: 'high error rate' },
          runCount: 14,
          errorRate: 0.21,
          p95DurationSeconds: 52,
          spend: { usd: 3.2, agentBudgetUSD: 5, tenantBudgetUSD: 20 },
          pendingApprovals: 2,
          lastEvalScore: 0.87,
        },
      ],
    }
    mockGetFleet.mockResolvedValue(fleet)

    render(
      <MemoryRouter>
        <NamespaceProvider>
          <FleetView />
        </NamespaceProvider>
      </MemoryRouter>,
    )

    const list = await screen.findByRole('list', { name: 'Fleet agents' })
    expect(screen.queryByRole('table')).not.toBeInTheDocument()
    expect(within(list).getByRole('link', { name: 'ops-investigator' })).toBeInTheDocument()
    expect(within(list).getByText('Degraded')).toBeInTheDocument()
    expect(within(list).getByRole('link', { name: '2 pending approvals for ops-investigator' })).toBeInTheDocument()

    // Secondary filters hidden behind collapsible Filters button
    const toggle = screen.getByRole('button', { name: 'Filters' })
    expect(toggle).toHaveAttribute('aria-expanded', 'false')
    expect(screen.queryByLabelText('Filter by health')).not.toBeInTheDocument()
    await userEvent.click(toggle)
    await userEvent.selectOptions(screen.getByLabelText('Filter by health'), 'degraded')
    expect(screen.getByRole('button', { name: 'Filters (1)' })).toBeInTheDocument()
  })

  it('SystemStatusPage renders scrollable 24-col heatmap and ScrollTable provider table on phone', async () => {
    const now = Math.floor(Date.now() / 1000)
    const samples = Array.from({ length: 24 }, (_, i) => ({
      time: now - (24 - i) * 3600,
      requestCount: 100 + i * 10,
      egressPublished: 40 + i,
      egressFailed: i % 5 === 0 ? 1 : 0,
      p50LatencyMs: 45 + i * 2,
      p95LatencyMs: 180 + i * 10,
      p99LatencyMs: 420 + i * 15,
      tokenThroughput: 1500 + i * 100,
    }))
    const status: SystemStatus = {
      stateConfigured: true,
      runHistoryConfigured: true,
      version: '0.22.1',
      subsystems: [{ name: 'redis', status: 'up', latencyMs: 3 }],
      modelProviders: [{ name: 'anthropic-prod', namespace: 'team-a', ready: true, latencyMs: 120, message: 'OK' }],
      metrics: {
        requestCount24h: 1240,
        p50LatencyMs: 65,
        p95LatencyMs: 320,
        p99LatencyMs: 640,
        tokenThroughput: 45000,
        egressPublished: 200,
        egressFailed: 2,
        samples,
      },
      alerts: [],
    }
    mockGetSystemStatus.mockResolvedValue(status)

    render(<SystemStatusPage navigateToTab={vi.fn()} />)

    const scrollRegion = await screen.findByRole('region', { name: 'Scrollable latency percentile heatmap' })
    expect(scrollRegion.style.overflowX).toBe('auto')
    expect(screen.getByRole('region', { name: 'Model providers' }).style.overflowX).toBe('auto')
    expect(screen.getByRole('radio', { name: '24h' }).style.minHeight).toBe('44px')
  })

  it('CostDashboard renders 2-col KPIs and horizontally scrollable daily bars on phone', async () => {
    const days = Array.from({ length: 14 }, (_, i) => ({
      date: `2026-12-${String(i + 1).padStart(2, '0')}`,
      usd: '1.5000',
      byOutcome: { Succeeded: '1.2000', Failed: '0.3000' },
    }))
    const data: CostData = {
      totalUSD: '21.0000',
      inFlightUSD: '0.4500',
      avgRunUSD: '0.3500',
      failedRunUSD: '4.2000',
      byAgent: { 'ops-investigator': '15.0000', coder: '6.0000' },
      byModel: { 'claude-sonnet-4-5': '21.0000' },
      byOutcome: { Succeeded: '16.8000', Failed: '4.2000' },
      byDay: days,
      untrackedCount: 0,
      untrackedSample: [],
      archiveUnavailable: false,
    }
    mockGetCosts.mockResolvedValue(data)

    render(<CostDashboard />)
    await waitFor(() => expect(screen.getByTestId('kpi-Total spend')).toHaveTextContent('$21.0000'))

    const chart = screen.getByRole('img', { name: /Daily spend stacked by outcome/i })
    expect(chart.style.width).toBe('max-content')
    expect(chart.parentElement?.style.overflowX).toBe('auto')
  })

  it('FrontierChart supports tap-to-toggle clamped tooltip and wraps table view in ScrollTable', async () => {
    const points = [
      { threshold: 0.3, costUsd: 0.0021, loss: 0.1 },
      { threshold: 0.5, costUsd: 0.0034, loss: 0.08, current: true },
      { threshold: 0.85, costUsd: 0.0061, loss: 0.02 },
    ]

    render(<FrontierChart points={points} proposed={0.3} />)
    const lastPt = screen.getByRole('button', { name: /Threshold 0\.85/ })
    expect(screen.queryByRole('tooltip')).not.toBeInTheDocument()

    // Tap activates tooltip with clamped left positioning
    fireEvent.click(lastPt)
    const tip = screen.getByRole('tooltip')
    expect(tip).toHaveTextContent('0.85')
    expect(tip.style.left).toContain('clamp(')

    // Tapping same point dismisses tooltip
    fireEvent.click(lastPt)
    expect(screen.queryByRole('tooltip')).not.toBeInTheDocument()

    // Table view is wrapped in ScrollTable
    fireEvent.click(screen.getByRole('button', { name: 'Show as table' }))
    const region = screen.getByRole('region', { name: 'Cost and quality loss by threshold' })
    expect(region.style.overflowX).toBe('auto')
  })

  it('RoutingInsightsView uses DefinitionList and ScrollTable on phone', async () => {
    const recs: RoutingRecommendation[] = [
      {
        name: 'rec-1',
        namespace: 'team-a',
        selector: 'adaptive',
        detector: 'threshold',
        agent: 'coder',
        summary: 'Lower threshold from 0.50 to 0.30',
        baseGeneration: 1,
        action: 'none',
        phase: 'Proposed',
        createdAt: '2026-12-24T00:00:00Z',
        canRequestApply: false,
        canRollback: false,
        evidence: {
          fromThreshold: 0.5,
          toThreshold: 0.3,
          samples: 80,
          frontier: [
            { threshold: 0.3, costUsd: 0.002, loss: 0.05 },
            { threshold: 0.5, costUsd: 0.005, loss: 0.04, current: true },
          ],
        },
      },
    ]
    const benches: RoutingBenchmark[] = [
      {
        name: 'bench-1',
        namespace: 'team-a',
        mode: 'reportOnly',
        agents: ['coder'],
        ready: true,
        perDayUSD: '2.00',
        sampledCalls: 25,
        judgedPairs: 20,
        categories: [{ agent: 'coder', category: 'stage:code', samples: 20, servedWins: 8, shadowWins: 6, ties: 6 }],
      },
    ]
    mockListRoutingRecommendations.mockResolvedValue(recs)
    mockListRoutingBenchmarks.mockResolvedValue(benches)

    const { container } = render(<RoutingInsightsView />)
    await screen.findByText('Lower threshold from 0.50 to 0.30')
    expect(container.querySelector('dl')?.style.gridTemplateColumns).toBe('1fr')

    await userEvent.click(screen.getByRole('tab', { name: 'Benchmarks' }))
    const region = await screen.findByRole('region', { name: 'Verdicts for bench-1' })
    expect(region.style.overflowX).toBe('auto')
  })

  it('SchedulesView uses DefinitionList for facts and ScrollTable for run history', async () => {
    const sched: ScheduleSummary = {
      name: 'morning-digest',
      namespace: 'team-a',
      target: 'digest-agent',
      targetKind: 'agent',
      schedule: '0 8 * * 1-5',
      timeZone: 'UTC',
      concurrencyPolicy: 'Forbid',
      suspended: false,
      state: 'active',
      nextRun: '2026-12-28T08:00:00Z',
      lastResult: { status: 'succeeded', at: '2026-12-25T08:00:12Z' },
      spentTodayUSD: '0.15',
      spentMonthUSD: '2.40',
      consecutiveFailures: 0,
      active: [],
      recentSkips: [],
      ownership: { owner: 'ui', editable: true, handoff: { pending: false } },
    }
    mockListSchedules.mockResolvedValue([sched])
    mockListScheduleRuns.mockResolvedValue({
      runs: [
        {
          name: 'morning-digest-20261225',
          namespace: 'team-a',
          kind: 'AgentRun',
          trigger: 'schedule',
          phase: 'Succeeded',
          spendUSD: '0.15',
          createdAt: '2026-12-25T08:00:00Z',
        },
      ],
      nextBefore: '',
    })

    const { container } = render(
      <MemoryRouter>
        <NamespaceProvider>
          <SchedulesView />
        </NamespaceProvider>
      </MemoryRouter>,
    )

    await screen.findByRole('listitem', { name: 'Schedule morning-digest' })
    expect(container.querySelector('dl')?.style.gridTemplateColumns).toBe('1fr')

    await userEvent.click(screen.getByRole('button', { name: 'History' }))
    const region = await screen.findByRole('region', { name: 'Run history for morning-digest' })
    expect(region.style.overflowX).toBe('auto')
    expect(within(region).getByRole('link', { name: 'morning-digest-20261225' })).toBeInTheDocument()
  })
})
