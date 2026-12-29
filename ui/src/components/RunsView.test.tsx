import { describe, it, expect, vi, beforeEach } from 'vitest'
import { render, screen, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'

const listRuns = vi.fn()
const listRunHistory = vi.fn()
vi.mock('../api/sse', () => ({
  listRuns: (...a: unknown[]) => listRuns(...a),
  listRunHistory: (...a: unknown[]) => listRunHistory(...a),
}))

import { RunsView } from './RunsView'

const run = (name: string, phase: string, extra: object = {}) => ({
  name, namespace: 'team-a', agentRef: 'coder', phase, spendUSD: '0.10', restartCount: 0, ...extra,
})

beforeEach(() => {
  vi.clearAllMocks()
  listRuns.mockResolvedValue([run('live-1', 'Running'), run('both', 'Succeeded')])
  listRunHistory.mockResolvedValue({
    runs: [run('both', 'Succeeded'), run('old-1', 'Failed')], total: 2, limit: 50, offset: 0,
  })
})

describe('RunsView', () => {
  it('merges live and archived runs and shows a run present in both once', async () => {
    render(<RunsView onNavigateToRun={vi.fn()} />)
    expect(await screen.findByRole('button', { name: 'View run live-1' })).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'View run old-1' })).toBeInTheDocument()
    expect(screen.getAllByRole('button', { name: 'View run both' })).toHaveLength(1)
    expect(screen.getByText('3 runs found')).toBeInTheDocument()
  })

  it('opens the live view for a live run and the archived view for a past one', async () => {
    const onOpen = vi.fn()
    render(<RunsView onNavigateToRun={onOpen} />)
    await userEvent.click(await screen.findByRole('button', { name: 'View run live-1' }))
    expect(onOpen).toHaveBeenLastCalledWith('live-1', 'team-a', 'live')
    await userEvent.click(screen.getByRole('button', { name: 'View run old-1' }))
    expect(onOpen).toHaveBeenLastCalledWith('old-1', 'team-a', 'archived')
  })

  it('filters by source', async () => {
    render(<RunsView onNavigateToRun={vi.fn()} />)
    await screen.findByRole('button', { name: 'View run live-1' })
    await userEvent.selectOptions(screen.getByLabelText('Filter by source'), 'archived')
    expect(screen.queryByRole('button', { name: 'View run live-1' })).not.toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'View run old-1' })).toBeInTheDocument()
  })

  it('separates what schedules started from what people started', async () => {
    listRuns.mockResolvedValue([run('mine', 'Running'), run('tick-1', 'Running', { schedule: 'digest', trigger: 'schedule' }), run('manual-1', 'Running', { schedule: 'digest', trigger: 'manual' })])
    render(<RunsView onNavigateToRun={vi.fn()} />)
    await screen.findByRole('button', { name: 'View run tick-1' })
    await userEvent.selectOptions(screen.getByLabelText('Filter by who started the run'), 'schedule')
    expect(screen.getByRole('button', { name: 'View run tick-1' })).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'View run mine' })).not.toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'View run old-1' })).not.toBeInTheDocument()
    await userEvent.selectOptions(screen.getByLabelText('Filter by who started the run'), 'people')
    expect(screen.queryByRole('button', { name: 'View run tick-1' })).not.toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'View run mine' })).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'View run manual-1' })).toBeInTheDocument()
  })

  it('still lists live runs when run history is not configured', async () => {
    listRunHistory.mockRejectedValue(new Error('HTTP 503'))
    render(<RunsView onNavigateToRun={vi.fn()} />)
    expect(await screen.findByRole('button', { name: 'View run live-1' })).toBeInTheDocument()
    expect(screen.getByRole('note')).toHaveTextContent(/Past runs are not being kept/)
  })

  it('sorts newest first by default, and oldest first when reversed', async () => {
    listRuns.mockResolvedValue([
      run('older', 'Succeeded', { startTime: '2026-11-01T10:00:00Z' }),
      run('newer', 'Succeeded', { startTime: '2026-11-03T10:00:00Z' }),
    ])
    listRunHistory.mockResolvedValue({ runs: [run('middle', 'Succeeded', { startTime: '2026-11-02T10:00:00Z' })], total: 1, limit: 50, offset: 0 })
    render(<RunsView onNavigateToRun={vi.fn()} />)
    await screen.findByRole('button', { name: 'View run newer' })
    const order = () => screen.getAllByRole('button', { name: /^View run / }).map((b) => b.getAttribute('aria-label')!.slice('View run '.length))
    expect(order()).toEqual(['newer', 'middle', 'older'])
    await userEvent.click(screen.getByRole('button', { name: 'Sort by Started' }))
    expect(order()).toEqual(['older', 'middle', 'newer'])
  })

  it('tells a new user what to do when there are no runs', async () => {
    listRuns.mockResolvedValue([])
    listRunHistory.mockResolvedValue({ runs: null, total: 0, limit: 50, offset: 0 })
    render(<RunsView onNavigateToRun={vi.fn()} />)
    const title = await screen.findByText('No runs yet')
    expect(within(title.parentElement!).getByText(/send it a message/i)).toBeInTheDocument()
  })

  it('pages live and archived runs together, 10 newest by default', async () => {
    const at = (i: number) => ({ startTime: new Date(Date.UTC(2026, 10, 1, 0, i)).toISOString() })
    listRuns.mockResolvedValue([run('live-new', 'Running', at(100))])
    const past = Array.from({ length: 25 }, (_, i) => run(`past-${i}`, 'Succeeded', at(50 - i)))
    listRunHistory.mockImplementation(async ({ limit, offset }: { limit: number; offset: number }) => (
      { runs: past.slice(offset, offset + limit), total: past.length, limit, offset }
    ))
    render(<RunsView onNavigateToRun={vi.fn()} />)
    await screen.findByRole('button', { name: 'View run live-new' })
    const rows = () => screen.queryAllByRole('button', { name: /^View run / })
    expect(rows()).toHaveLength(10)
    expect(screen.getByText('26 runs found')).toBeInTheDocument()
    expect(screen.getByText('1 of 3')).toBeInTheDocument()

    const size = screen.getByLabelText('Rows per page')
    expect(within(size).getAllByRole('option').map((o) => o.textContent)).toEqual(['10', '20', '50', '100'])

    await userEvent.click(screen.getByRole('button', { name: 'Next page' }))
    expect(await screen.findByRole('button', { name: 'View run past-9' })).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'View run live-new' })).not.toBeInTheDocument()
    expect(screen.getByText('2 of 3')).toBeInTheDocument()

    await userEvent.selectOptions(size, '50')
    expect(await screen.findByRole('button', { name: 'View run past-24' })).toBeInTheDocument()
    expect(rows()).toHaveLength(26)
    expect(screen.getByText('1 of 1')).toBeInTheDocument()
  })
})
