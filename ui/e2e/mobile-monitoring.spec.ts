import fs from 'node:fs'
import path from 'node:path'
import { test, expect, type Page } from '@playwright/test'

const SHOT_DIR = path.join(process.cwd(), 'test-results', 'mobile-screenshots')

function ensureShotDir() {
  fs.mkdirSync(SHOT_DIR, { recursive: true })
}

async function saveShot(page: Page, filename: string) {
  ensureShotDir()
  await page.screenshot({ path: path.join(SHOT_DIR, filename) })
}

async function assertPhoneMetrics(page: Page) {
  const metrics = await page.evaluate(() => {
    const doc = document.documentElement
    const main = document.querySelector('main')
    const mainRect = main ? main.getBoundingClientRect() : { width: 0, left: 0 }
    const inputSizes = (Array.from(document.querySelectorAll('input, select, textarea')) as HTMLElement[])
      .filter((el) => {
        const r = el.getBoundingClientRect()
        return r.width > 0 && r.height > 0 && !['checkbox', 'radio', 'range'].includes((el as HTMLInputElement).type)
      })
      .map((el) => parseFloat(getComputedStyle(el).fontSize))
    return {
      innerWidth: window.innerWidth,
      scrollWidth: doc.scrollWidth,
      mainWidth: mainRect.width,
      inputSizes,
    }
  })
  expect(metrics.scrollWidth, 'page must not overflow horizontally').toBeLessThanOrEqual(metrics.innerWidth)
  expect(metrics.mainWidth, '<main> must span phone viewport').toBeGreaterThanOrEqual(360)
  for (const sz of metrics.inputSizes) {
    expect(sz, 'visible input/select/textarea font size must be >=16px').toBeGreaterThanOrEqual(16)
  }
}

const WIDE_MD_TABLE = [
  '## Regional Latency Breakdown',
  '',
  '| Service Name | Availability Zone | P50 Latency | P95 Latency | P99 Latency | Error Rate | Pod Revision |',
  '| --- | --- | --- | --- | --- | --- | --- |',
  '| checkout-gateway | eu-west-1a | 24ms | 112ms | 418ms | 0.4% | rev-20261225-01 |',
  '| payments-ledger | us-east-1c | 31ms | 185ms | 692ms | 2.1% | rev-20261225-04 |',
  '| inventory-sync | ap-northeast-1b | 19ms | 88ms | 240ms | 0.1% | rev-20261225-02 |',
].join('\n')

function buildSamples() {
  const now = Math.floor(Date.now() / 1000)
  return Array.from({ length: 24 }, (_, i) => ({
    time: now - (24 - i) * 3600,
    requestCount: 420 + i * 18,
    egressPublished: 90 + i * 4,
    egressFailed: i % 6 === 0 ? 2 : 0,
    p50LatencyMs: 38 + (i % 5) * 9,
    p95LatencyMs: 140 + (i % 7) * 45,
    p99LatencyMs: 320 + (i % 4) * 95,
    tokenThroughput: 12000 + i * 650,
  }))
}

async function mockCommonApi(page: Page) {
  await page.addInitScript(() => {
    try { localStorage.setItem('agentorca-theme', 'dark') } catch { /* ignore */ }
  })
  await page.route('**/api/me**', (route) =>
    route.fulfill({
      status: 200,
      contentType: 'application/json',
      body: JSON.stringify({
        userId: 'ada',
        groups: ['platform'],
        tenant: { id: 'tnt_alpha', name: 'alpha' },
        workspaces: [{ name: 'team-a', namespace: 'team-a', primary: true }],
        roles: ['viewer', 'runner', 'builder', 'approver', 'operator', 'admin'],
      }),
    }),
  )
  await page.route('**/api/approvals**', (route) =>
    route.fulfill({
      status: 200,
      contentType: 'application/json',
      body: JSON.stringify({ approvals: [] }),
    }),
  )
  await page.route('**/api/system/status**', (route) =>
    route.fulfill({
      status: 200,
      contentType: 'application/json',
      body: JSON.stringify({
        stateConfigured: true,
        runHistoryConfigured: true,
        version: '0.22.1',
        subsystems: [
          { name: 'operator', status: 'up', latencyMs: 4, message: 'Leader active' },
          { name: 'redis', status: 'up', latencyMs: 2, message: 'Connected' },
          { name: 'postgres', status: 'up', latencyMs: 6, message: 'Archive ready' },
        ],
        modelProviders: [
          { name: 'anthropic-primary', namespace: 'team-a', ready: true, latencyMs: 145, message: 'Healthy endpoint' },
          { name: 'openai-fallback', namespace: 'team-a', ready: true, latencyMs: 192, message: 'Healthy endpoint' },
          { name: 'vllm-internal', namespace: 'platform-ml', ready: false, latencyMs: 0, message: 'Upstream timeout connecting to cluster inference gateway' },
        ],
        metrics: {
          requestCount24h: 18420,
          p50LatencyMs: 52,
          p95LatencyMs: 285,
          p99LatencyMs: 610,
          tokenThroughput: 482000,
          egressPublished: 3120,
          egressFailed: 4,
          samples: buildSamples(),
        },
        alerts: [],
      }),
    }),
  )
}

test.describe('Mobile Monitoring & Data Views (390x844 touch)', () => {
  test('RunsView collapses filters, renders mobile cards with sub-runs, and opens live & archived run detail', async ({ page }) => {
    await mockCommonApi(page)

    const liveRuns = [
      {
        name: 'run-triage-42',
        namespace: 'team-a',
        agentRef: 'ops-investigator',
        phase: 'Succeeded',
        input: 'Investigate checkout API latency spike across EU replicas',
        spendUSD: '0.1840',
        restartCount: 0,
        startTime: '2026-12-25T12:00:00Z',
        completionTime: '2026-12-25T12:00:34Z',
      },
      {
        name: 'run-triage-42-sub1',
        namespace: 'team-a',
        agentRef: 'db-profiler',
        phase: 'Succeeded',
        input: 'Inspect slow PostgreSQL queries on replica-eu-2',
        spendUSD: '0.0410',
        restartCount: 0,
        parentRunRef: 'run-triage-42',
        startTime: '2026-12-25T12:00:05Z',
        completionTime: '2026-12-25T12:00:20Z',
      },
    ]

    const archivedRuns = [
      {
        name: 'run-archive-19',
        namespace: 'team-a',
        agentRef: 'cost-auditor',
        phase: 'Failed',
        input: 'Audit weekly model spend anomalies across workspaces',
        spendUSD: '0.3200',
        restartCount: 1,
        startTime: '2026-12-24T09:00:00Z',
        completionTime: '2026-12-24T09:01:45Z',
      },
    ]

    const liveDetail = {
      ...liveRuns[0],
      output: WIDE_MD_TABLE,
      contextUsedTokens: 14200,
      maxContextTokens: 128000,
      routingDecisionsTotal: 2,
      routingDecisions: [
        { model: 'gpt-4o-mini', provider: 'openai', strategy: 'adaptive', reason: 'configured provider', confidence: '0.50' },
        { model: 'claude-sonnet-4-5', provider: 'anthropic', strategy: 'adaptive', reason: 'stage:investigate complex incident', confidence: '0.93' },
      ],
    }

    const archivedDetail = {
      ...archivedRuns[0],
      output: WIDE_MD_TABLE,
      podName: 'agent-cost-auditor-7f8d9c4b2a',
      resolvedModel: 'claude-sonnet-4-5',
      contextUsedTokens: 9800,
      maxContextTokens: 128000,
      tools: ['prometheus_query', 'postgres_read'],
      mcpServers: ['observability-mcp'],
      routingDecisions: [
        { model: 'claude-sonnet-4-5', provider: 'anthropic', strategy: 'hybrid', reason: 'stage:audit selected strong model', confidence: '0.89' },
      ],
      traceEntries: [
        {
          id: 1,
          ts: '2026-12-24T09:00:02.000Z',
          event: {
            type: 'modelSelected',
            model: 'claude-sonnet-4-5',
            provider: 'anthropic',
            strategy: 'hybrid',
            reason: 'stage:audit selected strong model',
            confidence: 0.89,
            stage: 'audit',
            path: 'rule:spend-analysis',
          },
        },
        {
          id: 2,
          ts: '2026-12-24T09:00:08.000Z',
          event: {
            type: 'toolResult',
            name: 'prometheus_query',
            backendType: 'mcp',
            backendRef: 'observability-mcp',
            result: WIDE_MD_TABLE,
            durationMs: 412,
          },
        },
      ],
    }

    // Single router for /api/runs* matching exact endpoints in ui/src/api/sse.ts & traceStream.ts
    await page.route('**/api/runs**', (route) => {
      const u = new URL(route.request().url())
      const p = u.pathname
      if (p === '/api/runs') {
        return route.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify(liveRuns) })
      }
      if (p === '/api/runs/page') {
        const rows = [
          ...liveRuns.map((r) => ({ ...r, source: 'live' })),
          ...archivedRuns.map((r) => ({ ...r, source: 'archived' })),
        ]
        return route.fulfill({
          status: 200,
          contentType: 'application/json',
          body: JSON.stringify({ runs: rows, total: rows.length, limit: 10, offset: 0, historyConfigured: true }),
        })
      }
      if (p === '/api/runs/history') {
        return route.fulfill({
          status: 200,
          contentType: 'application/json',
          body: JSON.stringify({ runs: archivedRuns, total: archivedRuns.length, limit: 50, offset: 0 }),
        })
      }
      if (p === '/api/runs/history/team-a/run-archive-19') {
        return route.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify(archivedDetail) })
      }
      if (p === '/api/runs/history/team-a/run-triage-42') {
        return route.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify({ ...archivedDetail, name: 'run-triage-42' }) })
      }
      if (p === '/api/runs/team-a/run-triage-42') {
        return route.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify(liveDetail) })
      }
      if (p.endsWith('/stream')) {
        return route.fulfill({ status: 200, contentType: 'text/event-stream', body: ': ok\n\n' })
      }
      if (p.endsWith('/feedback')) {
        return route.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify({ feedback: [] }) })
      }
      if (p.endsWith('/routing-events')) {
        return route.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify({ events: [] }) })
      }
      return route.fulfill({ status: 404, contentType: 'application/json', body: JSON.stringify({ error: 'not found' }) })
    })

    await page.route('**/api/boards**', (route) =>
      route.fulfill({
        status: 200,
        contentType: 'application/json',
        body: JSON.stringify({
          boards: [{ id: 'brd-9', namespace: 'team-a', topic: 'EU latency investigation', status: 'open' }],
        }),
      }),
    )

    // 1. /runs mobile cards + collapsed filters
    await page.goto('/runs')
    await expect(page.getByRole('list', { name: 'Runs' })).toBeVisible()
    await expect(page.getByRole('table')).toHaveCount(0)
    await assertPhoneMetrics(page)

    const filterBtn = page.getByRole('button', { name: 'Filters', exact: true })
    await expect(filterBtn).toHaveAttribute('aria-expanded', 'false')
    const filterBox = await filterBtn.boundingBox()
    expect(filterBox!.height).toBeGreaterThanOrEqual(44)
    await saveShot(page, 'pr3-01-runs-cards-390x844.png')

    // Expand filters and select a status
    await filterBtn.tap()
    await expect(page.getByLabel('Filter by status')).toBeVisible()
    await page.getByLabel('Filter by status').selectOption('Succeeded')
    await expect(page.getByRole('button', { name: 'Filters (1)' })).toBeVisible()
    await assertPhoneMetrics(page)
    await page.getByRole('button', { name: 'Reset filters' }).tap()
    await filterBtn.tap()

    // Expand sub-run card
    await page.getByRole('button', { name: /1 sub-run/i }).tap()
    await expect(page.getByRole('button', { name: 'View run run-triage-42-sub1' })).toBeVisible()

    // 2. Open live run detail (/runs/live/team-a/run-triage-42)
    await page.getByRole('button', { name: 'View run run-triage-42', exact: true }).tap()
    await expect(page).toHaveURL(/\/runs\/live\/team-a\/run-triage-42/)
    await expect(page.getByRole('heading', { name: /Investigate checkout API latency/ })).toBeVisible()
    await assertPhoneMetrics(page)

    // Collapsible Boards toggle works
    const boardsToggle = page.getByRole('button', { name: /Boards \(1\)/i })
    await expect(boardsToggle).toBeVisible()
    await boardsToggle.tap()
    await expect(page.getByRole('link', { name: 'EU latency investigation (open)' })).toBeVisible()

    // Wide markdown table scrolls horizontally inside .ao-md-table-wrap without breaking words
    const mdMetrics = await page.evaluate(() => {
      const wrap = document.querySelector('.ao-md-table-wrap') as HTMLElement | null
      const table = wrap?.querySelector('table') as HTMLElement | null
      const th = table?.querySelector('th') as HTMLElement | null
      return {
        found: Boolean(wrap && table),
        scrollWidth: wrap?.scrollWidth ?? 0,
        clientWidth: wrap?.clientWidth ?? 0,
        thWhiteSpace: th ? getComputedStyle(th).whiteSpace : '',
      }
    })
    expect(mdMetrics.found).toBe(true)
    expect(mdMetrics.scrollWidth).toBeGreaterThan(mdMetrics.clientWidth)
    expect(mdMetrics.thWhiteSpace).toBe('nowrap')
    await saveShot(page, 'pr3-02-live-run-detail-390x844.png')

    // Execution Trace tab -> TraceAccordion + RouterAccordion
    await page.getByRole('tab', { name: 'Execution Trace' }).tap()
    const traceBtn = page.getByRole('button', { name: /Execution Trace.*2 events/i })
    await expect(traceBtn).toBeVisible()
    await traceBtn.tap()
    await expect(page.getByTestId('routing-details')).toBeVisible()
    await page.getByRole('button', { name: /Model Router/i }).tap()
    await expect(page.getByText('stage:investigate complex incident')).toBeVisible()
    await assertPhoneMetrics(page)
    await saveShot(page, 'pr3-03-live-run-trace-390x844.png')

    // 3. Archived run detail (/runs/history/team-a/run-archive-19)
    await page.goto('/runs/history/team-a/run-archive-19')
    await expect(page.getByRole('heading', { name: /Audit weekly model spend/ })).toBeVisible()
    const backBtn = page.getByRole('button', { name: 'Back to run history' })
    expect((await backBtn.boundingBox())!.height).toBeGreaterThanOrEqual(44)
    await assertPhoneMetrics(page)
    await saveShot(page, 'pr3-04-archived-run-detail-390x844.png')
  })

  test('Operate / Fleet & Schedules render mobile cards, DefinitionList, and ScrollTable without overflow', async ({ page }) => {
    await mockCommonApi(page)

    await page.route('**/api/fleet**', (route) =>
      route.fulfill({
        status: 200,
        contentType: 'application/json',
        body: JSON.stringify({
          window: '24h',
          since: '2026-12-24T12:00:00Z',
          tenantSpendUSD: 6.4,
          tenantBudgetUSD: 25,
          agents: [
            {
              name: 'ops-investigator',
              namespace: 'team-a',
              maintainer: 'Platform SRE',
              published: true,
              owner: 'git',
              health: { status: 'degraded', reason: 'Elevated error rate over last 6h' },
              runCount: 24,
              errorRate: 0.17,
              p95DurationSeconds: 68,
              spend: { usd: 4.1, agentBudgetUSD: 5, tenantBudgetUSD: 25 },
              pendingApprovals: 2,
              lastEvalScore: 0.89,
            },
            {
              name: 'digest-agent',
              namespace: 'team-a',
              maintainer: 'Ops Team',
              published: true,
              owner: 'ui',
              health: { status: 'healthy', reason: 'All recent runs succeeded' },
              runCount: 12,
              errorRate: 0,
              p95DurationSeconds: 19,
              spend: { usd: 1.2, agentBudgetUSD: 10, tenantBudgetUSD: 25 },
              pendingApprovals: 0,
              lastEvalScore: 0.96,
            },
          ],
        }),
      }),
    )

    const schedules = [
      {
        name: 'weekday-morning-digest',
        namespace: 'team-a',
        target: 'digest-agent',
        targetKind: 'agent',
        schedule: '0 8 * * 1-5',
        timeZone: 'UTC',
        concurrencyPolicy: 'Forbid',
        suspended: false,
        state: 'active',
        nextRun: '2026-12-28T08:00:00Z',
        lastResult: { status: 'succeeded', at: '2026-12-25T08:00:14Z' },
        spentTodayUSD: '0.1800',
        spentMonthUSD: '3.4500',
        consecutiveFailures: 0,
        active: [],
        recentSkips: [],
        ownership: { owner: 'ui', editable: true, handoff: { pending: false } },
        notify: { slack: { app: 'orca-bot', channelID: 'C0REPORTS', channelName: '#ops-reports' } },
      },
    ]

    await page.route('**/api/schedules**', (route) => {
      const p = new URL(route.request().url()).pathname
      if (p.endsWith('/runs')) {
        return route.fulfill({
          status: 200,
          contentType: 'application/json',
          body: JSON.stringify({
            runs: [
              {
                name: 'weekday-morning-digest-20261225',
                namespace: 'team-a',
                kind: 'AgentRun',
                trigger: 'schedule',
                phase: 'Succeeded',
                spendUSD: '0.1800',
                createdAt: '2026-12-25T08:00:00Z',
              },
            ],
            nextBefore: '',
          }),
        })
      }
      return route.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify(schedules) })
    })

    // Fleet
    await page.goto('/operate/fleet')
    await expect(page.getByRole('list', { name: 'Fleet agents' })).toBeVisible()
    await expect(page.getByRole('table')).toHaveCount(0)
    await expect(page.getByRole('link', { name: '2 pending approvals for ops-investigator' })).toBeVisible()
    await assertPhoneMetrics(page)
    await saveShot(page, 'pr3-05-operate-fleet-390x844.png')

    // Expand fleet filters
    await page.getByRole('button', { name: 'Filters' }).tap()
    await expect(page.getByLabel('Filter by health')).toBeVisible()
    await assertPhoneMetrics(page)

    // Schedules
    await page.goto('/operate/schedules')
    await expect(page.getByRole('listitem', { name: 'Schedule weekday-morning-digest' })).toBeVisible()
    await page.getByRole('button', { name: 'History' }).tap()
    await expect(page.getByRole('region', { name: 'Run history for weekday-morning-digest' })).toBeVisible()
    await assertPhoneMetrics(page)
    await saveShot(page, 'pr3-06-operate-schedules-390x844.png')
  })

  test('Operate / Costs, Model Routing (tap tooltip + ScrollTable), and System Status (24-col heatmap) work on phone', async ({ page }) => {
    await mockCommonApi(page)

    const byDay = Array.from({ length: 14 }, (_, i) => ({
      date: `2026-12-${String(i + 12).padStart(2, '0')}`,
      usd: (1.2 + (i % 4) * 0.45).toFixed(4),
      byOutcome: {
        Succeeded: (1.0 + (i % 4) * 0.35).toFixed(4),
        Failed: (0.2 + (i % 4) * 0.1).toFixed(4),
      },
    }))

    await page.route('**/api/costs**', (route) =>
      route.fulfill({
        status: 200,
        contentType: 'application/json',
        body: JSON.stringify({
          totalUSD: '24.8500',
          inFlightUSD: '0.4200',
          avgRunUSD: '0.3106',
          failedRunUSD: '3.6000',
          byAgent: { 'ops-investigator': '14.2000', 'cost-auditor': '6.4500', 'digest-agent': '4.2000' },
          byModel: { 'claude-sonnet-4-5': '18.6000', 'gpt-4o-mini': '6.2500' },
          byOutcome: { Succeeded: '21.2500', Failed: '3.6000' },
          byDay,
          untrackedCount: 0,
          untrackedSample: [],
          archiveUnavailable: false,
        }),
      }),
    )

    await page.route('**/api/routing/recommendations**', (route) =>
      route.fulfill({
        status: 200,
        contentType: 'application/json',
        body: JSON.stringify({
          recommendations: [
            {
              name: 'adaptive-threshold-1',
              namespace: 'team-a',
              selector: 'adaptive-default',
              detector: 'threshold',
              agent: 'ops-investigator',
              category: 'stage:triage',
              summary: 'Lower routing threshold from 0.65 to 0.40 for triage queries',
              patch: '{"spec":{"baseThreshold":0.40}}',
              baseGeneration: 4,
              action: 'none',
              phase: 'Proposed',
              createdAt: '2026-12-24T00:00:00Z',
              canRequestApply: true,
              canRollback: false,
              evidence: {
                samples: 140,
                fromThreshold: 0.65,
                toThreshold: 0.4,
                deltaCostUsd: -0.0028,
                lossChange: 0.012,
                lossChangeHi: 0.025,
                frontier: [
                  { threshold: 0.25, costUsd: 0.0018, loss: 0.14 },
                  { threshold: 0.4, costUsd: 0.0029, loss: 0.05 },
                  { threshold: 0.65, costUsd: 0.0057, loss: 0.04, current: true },
                  { threshold: 0.85, costUsd: 0.0078, loss: 0.01 },
                ],
              },
            },
          ],
        }),
      }),
    )

    await page.route('**/api/routing/benchmarks**', (route) =>
      route.fulfill({
        status: 200,
        contentType: 'application/json',
        body: JSON.stringify({
          benchmarks: [
            {
              name: 'weekly-shadow-bench',
              namespace: 'team-a',
              mode: 'proposeApply',
              agents: ['ops-investigator', 'digest-agent'],
              ready: true,
              judge: 'claude-opus-4-1',
              sampleRate: '0.10',
              perDayUSD: '5.00',
              shadowSpendTodayUSD: '1.1200',
              sampledCalls: 64,
              judgedPairs: 58,
              judgeInconsistentRate: '0.06',
              categories: [
                { agent: 'ops-investigator', category: 'stage:triage', samples: 38, servedWins: 14, shadowWins: 12, ties: 12 },
                { agent: 'digest-agent', category: 'stage:summarize', samples: 20, servedWins: 6, shadowWins: 4, ties: 10 },
              ],
            },
          ],
        }),
      }),
    )

    // 1. Costs
    await page.goto('/operate/costs')
    await expect(page.getByTestId('kpi-Total spend')).toHaveText('$24.8500')
    await assertPhoneMetrics(page)
    await saveShot(page, 'pr3-07-operate-costs-390x844.png')

    // 2. Model routing -> FrontierChart tap tooltip clamped inside viewport + Benchmarks ScrollTable
    await page.goto('/operate/routing')
    await expect(page.getByText(/Lower routing threshold from 0.65 to 0.40/)).toBeVisible()
    await assertPhoneMetrics(page)

    // Tap right-most frontier point and verify tooltip stays within 390px viewport
    await page.getByRole('button', { name: /Threshold 0\.85/ }).tap()
    const tip = page.getByRole('tooltip')
    await expect(tip).toBeVisible()
    const tipBox = await tip.boundingBox()
    expect(tipBox).not.toBeNull()
    expect(tipBox!.x).toBeGreaterThanOrEqual(0)
    expect(tipBox!.x + tipBox!.width).toBeLessThanOrEqual(390)
    await saveShot(page, 'pr3-08-operate-routing-frontier-390x844.png')

    // Toggle FrontierChart to table view
    await page.getByRole('button', { name: 'Show as table' }).tap()
    await expect(page.getByRole('region', { name: 'Cost and quality loss by threshold' })).toBeVisible()
    await assertPhoneMetrics(page)

    // Switch to Benchmarks tab
    await page.getByRole('tab', { name: 'Benchmarks' }).tap()
    await expect(page.getByRole('region', { name: 'Verdicts for weekly-shadow-bench' })).toBeVisible()
    await assertPhoneMetrics(page)
    await saveShot(page, 'pr3-09-operate-routing-benchmarks-390x844.png')

    // 3. System status (24-col heatmap scrolls internally; page stays <= 390px)
    await page.goto('/operate/status')
    const heatRegion = page.getByRole('region', { name: 'Scrollable latency percentile heatmap' })
    await expect(heatRegion).toBeVisible()
    await assertPhoneMetrics(page)
    const heatScroll = await heatRegion.evaluate((el) => ({ scrollWidth: el.scrollWidth, clientWidth: el.clientWidth }))
    expect(heatScroll.scrollWidth).toBeGreaterThan(heatScroll.clientWidth)
    await saveShot(page, 'pr3-10-operate-status-dark-390x844.png')

    // Light mode spot check
    await page.getByRole('button', { name: 'Switch to light theme' }).tap()
    await expect(page.locator('html')).toHaveClass(/light/)
    await assertPhoneMetrics(page)
    await saveShot(page, 'pr3-11-operate-status-light-390x844.png')
  })
})
