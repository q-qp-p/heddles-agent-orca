import fs from 'node:fs'
import path from 'node:path'
import { test, expect, type Page, type Route } from '@playwright/test'

/**
 * Mobile (390x844, touch) coverage for Build and Evaluate, plus a horizontal-overflow
 * sweep over every route in ui/src/routes.tsx. Every mocked path and body shape here
 * mirrors the client in ui/src/api (builder.ts, evals.ts, revisions.ts, catalog.ts, sse.ts).
 */

const SHOT_DIR = path.join(process.cwd(), 'test-results', 'mobile-screenshots')

async function saveShot(page: Page, filename: string) {
  fs.mkdirSync(SHOT_DIR, { recursive: true })
  await page.screenshot({ path: path.join(SHOT_DIR, filename) })
}

async function assertNoOverflow(page: Page, where: string) {
  const m = await page.evaluate(() => {
    const doc = document.documentElement
    const wide = Array.from(document.querySelectorAll('body *'))
      .filter((el) => {
        const r = (el as HTMLElement).getBoundingClientRect()
        return r.width > 0 && r.right > window.innerWidth + 1 && !(el as HTMLElement).closest('.ao-scroll-x, [data-scroll], table, pre, [role="tablist"]')
      })
      .slice(0, 5)
      .map((el) => `${el.tagName.toLowerCase()}.${(el as HTMLElement).className || ''}`.slice(0, 80))
    return { innerWidth: window.innerWidth, scrollWidth: doc.scrollWidth, bodyScrollWidth: document.body.scrollWidth, wide }
  })
  expect(m.scrollWidth, `${where}: documentElement overflows horizontally (${m.wide.join(', ')})`).toBeLessThanOrEqual(m.innerWidth)
  expect(m.bodyScrollWidth, `${where}: body overflows horizontally`).toBeLessThanOrEqual(m.innerWidth)
}

async function assertPhoneInputs(page: Page, where: string) {
  const sizes = await page.evaluate(() =>
    (Array.from(document.querySelectorAll('input, select, textarea')) as HTMLInputElement[])
      .filter((el) => {
        const r = el.getBoundingClientRect()
        return r.width > 0 && r.height > 0 && !['checkbox', 'radio', 'range', 'hidden'].includes(el.type)
      })
      .map((el) => parseFloat(getComputedStyle(el).fontSize)),
  )
  for (const sz of sizes) expect(sz, `${where}: input font size must be >=16px`).toBeGreaterThanOrEqual(16)
}

// ── Fixtures (shapes from ui/src/api) ───────────────────────────────────────

const NS = 'team-a'
const LONG = 'support-triage-assistant-with-an-extremely-long-unbroken-name-that-must-wrap-0123456789'

const ME = {
  userId: 'ada',
  groups: ['platform'],
  tenant: { id: 'tnt_alpha', name: 'alpha' },
  workspaces: [{ name: 'team-a', namespace: NS, primary: true }],
  roles: ['viewer', 'runner', 'builder', 'approver', 'operator', 'admin'],
}

const catalogEntry = (name: string, published: boolean) => ({
  name,
  namespace: NS,
  description: 'Triage incoming support tickets and draft a first reply for a human to review.',
  exampleInputs: ['Where is my order 1042?'],
  maintainer: 'ada',
  published,
  conversational: published,
  template: false,
  tools: ['web-search'],
  modelSelector: 'default',
  runCount: 12,
  typicalCostUSD: 0.04,
  ownership: { owner: 'ui', editable: true, handoff: { pending: false } },
})

const agentObject = (name: string) => ({
  apiVersion: 'agentorca.io/v1alpha1',
  kind: 'Agent',
  metadata: { name, namespace: NS, resourceVersion: '4711', annotations: { 'agentorca.io/description': 'Triage tickets' } },
  spec: {
    modelSelectorRef: 'default',
    systemPrompt: 'You triage support tickets. '.repeat(8),
    tools: ['web-search'],
  },
  ownership: { owner: 'ui', editable: true, handoff: { pending: false } },
})

const BUILDER_OPTIONS = {
  modelSelectors: [{ name: 'default', namespace: NS, description: 'Balanced quality and cost' }],
  tools: [{ name: 'web-search', namespace: NS, description: 'Search the public web and return the top results with their snippets' }],
  mcpServers: [{ name: 'tickets-mcp', namespace: NS, description: 'Read and update tickets' }],
  knowledgeBases: [{ name: 'support-handbook', namespace: NS }],
  guardrailPolicies: [],
  draft: { available: false, reason: 'No model is set up for drafting.' },
}

const DATASET = {
  id: 7,
  namespace: NS,
  name: `refund-questions-${LONG}`,
  description: 'Real refund questions from the last quarter.',
  agent: 'support-triage',
  version: 3,
  caseCount: 24,
  createdBy: 'ada',
  createdAt: '2026-12-01T10:00:00Z',
  updatedAt: '2026-12-20T10:00:00Z',
}

const CASES = [1, 2, 3].map((i) => ({
  id: i,
  datasetId: 7,
  addedIn: 1,
  input: `Customer ${i} asks: where is my refund for order ${1000 + i}, it has been 14 days already?`,
  reference: 'The refund was issued on day 3 and should arrive within 5 business days.',
  referenceKind: 'example',
  tags: ['refund', `batch-${i}`],
  weight: 1,
  redacted: false,
  createdAt: '2026-12-01T10:00:00Z',
}))

const GRADERS = [
  { id: 1, datasetId: 7, name: 'mentions-refund-date', kind: 'contains', config: { value: 'business days' }, weight: 1, required: true, createdBy: 'ada', createdAt: '2026-12-01T10:00:00Z', updatedAt: '2026-12-01T10:00:00Z' },
  { id: 2, datasetId: 7, name: 'cost-cap', kind: 'max_cost', config: { usd: 0.05 }, weight: 1, required: false, createdBy: 'ada', createdAt: '2026-12-01T10:00:00Z', updatedAt: '2026-12-01T10:00:00Z' },
]

const arm = (label: string, passRate: number) => ({
  label, cases: 24, skipped: 0, passed: Math.round(24 * passRate), excludedError: 0, excludedPending: 0,
  passRate, passRateCi: { lo: passRate - 0.12, hi: Math.min(1, passRate + 0.1) }, meanScore: passRate, failureRate: 1 - passRate,
  costTotalUsd: 0.84, costMedianUsd: 0.035, costIncomplete: false, hasLatency: true, latencyP50Ms: 1800, latencyP95Ms: 4200,
  repeatedCases: 0, flakyCases: 0, stability: 1,
})

const EXPERIMENT = {
  id: 31,
  namespace: NS,
  datasetId: 7,
  datasetVersion: 3,
  name: 'draft-vs-published',
  status: 'complete',
  arms: [
    { label: 'published', kind: 'agent', agent: 'support-triage' },
    { label: 'draft', kind: 'agent', agent: 'support-triage', revision: 5 },
  ],
  repeats: 1,
  budgetUsd: 2,
  spentUsd: 1.68,
  resultsDone: 48,
  resultsTotal: 48,
  warnings: [],
  createdBy: 'ada',
  createdAt: '2026-12-21T09:00:00Z',
  startedAt: '2026-12-21T09:00:05Z',
  finishedAt: '2026-12-21T09:06:00Z',
  summary: {
    spentUsd: 1.68,
    comparison: {
      baseline: 'published',
      arms: [arm('published', 0.71), arm('draft', 0.83)],
      comparisons: [{
        baseline: 'published', candidate: 'draft', pairs: 24, skipped: 0,
        verdict: { verdict: 'better', conclusive: true, nonInferior: true, margin: 0.05, minCases: 20, reason: 'The draft passed more cases and no case got worse.' },
        regressedCases: [], improvedCases: [1, 2], skippedCases: [],
      }],
      excludedError: 0,
      excludedPending: 0,
    },
  },
}

const RESULTS = CASES.flatMap((c) => ['published', 'draft'].map((a, i) => ({
  id: c.id * 10 + i, datasetId: 7, caseId: c.id, output: `Reply for case ${c.id} from ${a}. `.repeat(6), toolCalls: ['web-search'],
  costUsd: 0.03, latencyMs: 1700, casePass: a === 'draft', createdAt: '2026-12-21T09:01:00Z', arm: a, experimentId: 31, repeat: 1, phase: 'done',
  grades: [{ graderId: 1, grader: 'mentions-refund-date', kind: 'contains', score: a === 'draft' ? 1 : 0, pass: a === 'draft', detail: 'looked for "business days"', status: 'ok' }],
})))

const REVIEW = {
  status: 'complete',
  progress: { pending: 1, done: 0, closed: 0 },
  items: [{
    id: 90, experimentId: 31, caseId: 1, grader: 'tone', scale: 'passfail', instructions: 'Is the reply polite and clear?',
    input: CASES[0].input, reference: CASES[0].reference, output: RESULTS[1].output, status: 'pending',
  }],
}

const REVISIONS = {
  revisions: [
    { revision: 5, action: 'update', userId: 'ada', createdAt: '2026-12-20T10:00:00Z', summary: 'Changed instructions and added the web-search tool for fresher answers', resourceVersion: '4711' },
    { revision: 4, action: 'restore', userId: 'grace', createdAt: '2026-12-18T10:00:00Z', restoredFrom: 2 },
    { revision: 1, action: 'create', userId: 'ada', createdAt: '2026-12-01T10:00:00Z' },
  ],
  next: '',
}

const GATE_STATE = {
  gate: { id: 1, namespace: NS, agent: 'support-triage', datasetId: 7, baselineRevision: 4, margin: 0.05, minCases: 20, budgetUsd: 2, enabled: true, updatedBy: 'ada' },
  decision: { status: 'passed', reason: 'The latest evaluation passed.', experimentId: 31 },
  overrideAllowed: true,
}

const WORKFLOW = {
  name: 'nightly-digest', namespace: NS, description: 'Summarise the day', mode: 'template', parameters: [],
  phase: 'Succeeded', stepCount: 3, totalSpendUSD: '0.0000',
}

const json = (route: Route, body: unknown, status = 200) =>
  route.fulfill({ status, contentType: 'application/json', body: JSON.stringify(body) })

/** One handler for /api/**: real paths and shapes for Build and Evaluate, an empty list for the rest. */
async function mockApi(page: Page, theme: 'dark' | 'light' = 'dark') {
  await page.addInitScript((t) => {
    try { localStorage.setItem('agentorca-theme', t) } catch { /* ignore */ }
  }, theme)

  await page.route('**/api/**', (route) => {
    const req = route.request()
    const url = new URL(req.url())
    const p = url.pathname
    const m = req.method()

    if (p === '/api/me') return json(route, ME)

    // Builder (api/builder.ts)
    if (p === '/api/builder/options') return json(route, BUILDER_OPTIONS)
    if (p === '/api/builder/check' && m === 'POST') return json(route, { valid: true, experiment: { ...EXPERIMENT, status: 'running', summary: undefined }, comparedWithPublished: true, capped: false })
    if (p.endsWith('/revisions') && m === 'GET') return json(route, REVISIONS)
    if (/\/revisions\/\d+$/.test(p)) return json(route, { ...REVISIONS.revisions[0], object: agentObject('support-triage') })
    if (p.startsWith('/api/resources/') && url.searchParams.get('dryRun') === 'true') return json(route, agentObject('support-triage'))
    if (/^\/api\/resources\/agents\/[^/]+\/[^/]+$/.test(p) && m === 'GET') return json(route, agentObject(decodeURIComponent(p.split('/').pop()!)))
    if (p === '/api/catalog') return json(route, [catalogEntry('support-triage', true), catalogEntry(LONG, false), { ...catalogEntry('triage-starter', false), template: true, templateGroup: 'Support' }])

    // Evaluate (api/evals.ts)
    if (p === '/api/evals/datasets') return json(route, { datasets: [DATASET] })
    if (p === '/api/evals/datasets/7') return json(route, DATASET)
    if (p === '/api/evals/datasets/7/cases') return json(route, { cases: CASES, nextCursor: '', datasetVersion: 3 })
    if (p === '/api/evals/datasets/7/graders') return json(route, { graders: GRADERS })
    if (p === '/api/evals/experiments') return json(route, { experiments: [EXPERIMENT], nextCursor: '' })
    if (p === '/api/evals/experiments/31') return json(route, EXPERIMENT)
    if (p === '/api/evals/experiments/31/results') return json(route, { results: RESULTS, nextCursor: '' })
    if (p === '/api/evals/experiments/31/summary') return json(route, { experimentId: 31, status: 'complete', live: false, partial: false, summary: EXPERIMENT.summary })
    if (p === '/api/evals/experiments/31/review') return json(route, REVIEW)
    if (p.startsWith('/api/evals/gates/')) return json(route, GATE_STATE)
    if (p.startsWith('/api/evals/')) return json(route, {})

    // Agents, workflows and settings lists used by the sweep.
    if (p === '/api/agents') return json(route, [{ name: 'support-triage', namespace: NS, modelSelectorRef: 'default', framework: 'langgraph', tools: ['web-search'], serviceAccountName: 'default' }])
    if (p === '/api/modelselectors') return json(route, [{ name: 'default', namespace: NS, strategy: 'adaptive' }])
    if (p === '/api/workflows') return json(route, [WORKFLOW])
    if (p === '/api/approvals') return json(route, { approvals: [] })
    if (p === '/api/boards') return json(route, [])
    if (p === '/api/my/runs') return json(route, { scope: 'user', userId: 'ada', runs: [] })
    if (p === '/api/runs/history') return json(route, { runs: [], nextCursor: '' })
    if (p === '/api/runs/page') return json(route, { runs: [], total: 0, limit: 10, offset: 0, historyConfigured: true })
    if (p === '/api/system/status') {
      return json(route, { stateConfigured: true, runHistoryConfigured: true, version: '0.22.1', subsystems: [], modelProviders: [], metrics: { requestCount24h: 0, p50LatencyMs: 0, p95LatencyMs: 0, p99LatencyMs: 0, tokenThroughput: 0, egressPublished: 0, egressFailed: 0, samples: [] }, alerts: [] })
    }
    if (p === '/api/chat-apps' || p === '/api/inbound-kinds' || p === '/api/triggers' || p === '/api/widget-keys' || p === '/api/inbound-connections') return json(route, [])
    if (/^\/api\/knowledge\/[^/]+\/[^/]+\/documents$/.test(p)) {
      return json(route, { documents: [], totalBytes: 0, limits: { maxDocBytes: 65536, maxDocs: 50, maxTotalBytes: 1048576, types: ['text/plain'] }, editable: true })
    }
    // Everything else: an empty list is what the clients treat as "nothing here yet".
    return json(route, [])
  })
}

// Every route in ui/src/routes.tsx, with parameters filled in.
const SWEEP_ROUTES = [
  '/', '/agents', '/agents/templates', `/agents/templates/${NS}/triage-starter`, `/agents/details/${NS}/support-triage`,
  `/agents/published/${NS}/support-triage`, `/agents/definitions/${NS}/support-triage`,
  '/runs', `/runs/live/${NS}/run-1`, `/runs/history/${NS}/run-1`, '/approvals', '/boards', `/boards/${NS}/brd-demo-1`, '/connections',
  '/build', '/build/new', `/build/${NS}/support-triage`, `/build/${NS}/${LONG}`,
  '/evaluate', '/evaluate/7', '/evaluate/experiments', '/evaluate/experiments/31', '/evaluate/experiments/31/review',
  '/operate', '/operate/fleet', '/operate/schedules', '/operate/costs', '/operate/routing', '/operate/status',
  '/workflows', `/workflows/${NS}/nightly-digest`,
  '/settings', '/settings/providers', `/settings/providers/${NS}/anthropic`, '/settings/models', `/settings/models/${NS}/default`,
  '/settings/connections', `/settings/connections/mcp/${NS}/tickets-mcp`, `/settings/connections/tools/${NS}/web-search`,
  '/settings/chat-apps', '/settings/event-sources', '/settings/knowledge', `/settings/knowledge/${NS}/support-handbook`,
]

test.describe('Mobile Build (390x844 touch)', () => {
  test('the builder stacks its columns, scrolls its tabs and reaches History and Quality', async ({ page }) => {
    await mockApi(page)
    await page.goto(`/build/${NS}/support-triage`)
    await expect(page.getByRole('heading', { name: 'support-triage' }).first()).toBeVisible()
    await assertNoOverflow(page, 'builder edit')
    await assertPhoneInputs(page, 'builder edit')

    // The editing column and the check/test column stack: same left edge, full width.
    const main = await page.locator('#panel-edit').boundingBox()
    const side = await page.getByRole('complementary', { name: 'Check and test' }).boundingBox()
    expect(main && side).toBeTruthy()
    expect(Math.abs(main!.x - side!.x)).toBeLessThanOrEqual(1)
    expect(side!.y).toBeGreaterThan(main!.y)

    for (const tab of ['Edit', 'History', 'Quality'] as const) {
      const t = page.getByRole('tab', { name: tab })
      const box = await t.boundingBox()
      expect(box!.height, `${tab} tab touch target`).toBeGreaterThanOrEqual(44)
    }

    await page.getByRole('tab', { name: 'History' }).tap()
    await expect(page.locator('#panel-history')).toBeVisible()
    await assertNoOverflow(page, 'builder history')

    await page.getByRole('tab', { name: 'Quality' }).tap()
    await expect(page.locator('#panel-quality')).toBeVisible()
    await assertNoOverflow(page, 'builder quality')
    await saveShot(page, 'builder-quality-390.png')
  })

  test('YAML view and a new agent do not overflow', async ({ page }) => {
    await mockApi(page)
    await page.goto('/build/new')
    await expect(page.getByRole('heading', { name: 'New agent' }).first()).toBeVisible()
    await assertNoOverflow(page, 'builder new')
    await page.getByRole('button', { name: 'YAML' }).tap()
    await expect(page.getByRole('textbox').first()).toBeVisible()
    await assertNoOverflow(page, 'builder yaml')
    await assertPhoneInputs(page, 'builder yaml')
  })

  test('Build home lists agents with 44px actions', async ({ page }) => {
    await mockApi(page)
    await page.goto('/build')
    await expect(page.getByRole('link', { name: 'Create an agent' })).toBeVisible()
    const box = await page.getByRole('link', { name: 'Create an agent' }).boundingBox()
    expect(box!.height).toBeGreaterThanOrEqual(44)
    await assertNoOverflow(page, 'build home')
  })
})

test.describe('Mobile Evaluate (390x844 touch)', () => {
  test('datasets, dataset detail, experiments, experiment detail and review fit the phone', async ({ page }) => {
    await mockApi(page)

    await page.goto('/evaluate')
    await expect(page.getByText('refund-questions').first()).toBeVisible()
    await assertNoOverflow(page, 'evaluate home')
    await assertPhoneInputs(page, 'evaluate home')

    await page.goto('/evaluate/7')
    await expect(page.getByText('refund-questions').first()).toBeVisible()
    await assertNoOverflow(page, 'dataset detail')
    await assertPhoneInputs(page, 'dataset detail')

    await page.goto('/evaluate/experiments')
    await expect(page.getByText('draft-vs-published').first()).toBeVisible()
    await assertNoOverflow(page, 'experiments')
    await assertPhoneInputs(page, 'experiments')

    await page.goto('/evaluate/experiments/31')
    await expect(page.getByText('draft-vs-published').first()).toBeVisible()
    await assertNoOverflow(page, 'experiment detail')
    await saveShot(page, 'evaluate-experiment-390.png')

    await page.goto('/evaluate/experiments/31/review')
    await expect(page.getByText('Is the reply polite and clear?').first()).toBeVisible()
    await assertNoOverflow(page, 'experiment review')
  })
})

test.describe('Mobile overflow sweep (390px)', () => {
  for (const theme of ['dark', 'light'] as const) {
    test(`no route scrolls horizontally in ${theme} mode`, async ({ page }) => {
      test.setTimeout(180_000)
      await mockApi(page, theme)
      const failures: string[] = []
      for (const route of SWEEP_ROUTES) {
        await page.goto(route)
        await page.waitForLoadState('networkidle')
        const m = await page.evaluate(() => ({ iw: window.innerWidth, sw: document.documentElement.scrollWidth, bw: document.body.scrollWidth }))
        if (m.sw > m.iw || m.bw > m.iw) failures.push(`${route}: scrollWidth ${Math.max(m.sw, m.bw)} > ${m.iw}`)
      }
      expect(failures, failures.join('\n')).toEqual([])
    })
  }
})
