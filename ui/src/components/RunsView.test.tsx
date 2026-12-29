import { describe, it, expect, vi, beforeEach } from 'vitest'
import { render, screen, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'

const listRunPage = vi.fn()
vi.mock('../api/sse', () => ({
  listRunPage: (...a: unknown[]) => listRunPage(...a),
}))

import { RunsView } from './RunsView'

const run = (name: string, phase: string, extra: object = {}) => ({
  name, namespace: 'team-a', agentRef: 'coder', phase, spendUSD: '0.10', source: 'live', ...extra,
})
const past = (name: string, phase: string, extra: object = {}) => run(name, phase, { source: 'archived', ...extra })
const page = (runs: object[], total = runs.length, extra: object = {}) =>
  ({ runs, total, limit: 10, offset: 0, historyConfigured: true, ...extra })

beforeEach(() => {
  vi.clearAllMocks()
  listRunPage.mockResolvedValue(page([run('live-1', 'Running'), past('old-1', 'Failed')]))
})

describe('RunsView', () => {
  it('asks the server for one page only', async () => {
    listRunPage.mockResolvedValue(page([run('live-1', 'Running')], 35))
    render(<RunsView onNavigateToRun={vi.fn()} />)
    await screen.findByRole('button', { name: 'View run live-1' })
    expect(screen.getByText('35 runs found')).toBeInTheDocument()
    expect(listRunPage).toHaveBeenLastCalledWith(expect.objectContaining({ limit: 10, offset: 0 }))
  })

  it('opens the live view for a live run and the archived view for a past one', async () => {
    const onOpen = vi.fn()
    render(<RunsView onNavigateToRun={onOpen} />)
    await userEvent.click(await screen.findByRole('button', { name: 'View run live-1' }))
    expect(onOpen).toHaveBeenLastCalledWith('live-1', 'team-a', 'live')
    await userEvent.click(screen.getByRole('button', { name: 'View run old-1' }))
    expect(onOpen).toHaveBeenLastCalledWith('old-1', 'team-a', 'archived')
  })

  it('leaves the source and started-by filters to the server', async () => {
    render(<RunsView onNavigateToRun={vi.fn()} />)
    await screen.findByRole('button', { name: 'View run live-1' })
    await userEvent.selectOptions(screen.getByLabelText('Filter by source'), 'archived')
    expect(listRunPage).toHaveBeenLastCalledWith(expect.objectContaining({ source: 'archived', offset: 0 }))
    await userEvent.selectOptions(screen.getByLabelText('Filter by who started the run'), 'schedule')
    expect(listRunPage).toHaveBeenLastCalledWith(expect.objectContaining({ startedBy: 'schedule' }))
  })

  it('still lists live runs when run history is not configured', async () => {
    listRunPage.mockResolvedValue(page([run('live-1', 'Running')], 1, { historyConfigured: false }))
    render(<RunsView onNavigateToRun={vi.fn()} />)
    expect(await screen.findByRole('button', { name: 'View run live-1' })).toBeInTheDocument()
    expect(screen.getByRole('note')).toHaveTextContent(/Past runs are not being kept/)
  })

  it('sorts newest first by default, and oldest first when reversed', async () => {
    listRunPage.mockResolvedValue(page([
      run('newer', 'Succeeded', { startTime: '2026-11-03T10:00:00Z' }),
      past('middle', 'Succeeded', { startTime: '2026-11-02T10:00:00Z' }),
      run('older', 'Succeeded', { startTime: '2026-11-01T10:00:00Z' }),
    ]))
    render(<RunsView onNavigateToRun={vi.fn()} />)
    await screen.findByRole('button', { name: 'View run newer' })
    const order = () => screen.getAllByRole('button', { name: /^View run / }).map((b) => b.getAttribute('aria-label')!.slice('View run '.length))
    expect(order()).toEqual(['newer', 'middle', 'older'])
    await userEvent.click(screen.getByRole('button', { name: 'Sort by Started' }))
    expect(order()).toEqual(['older', 'middle', 'newer'])
  })

  it('tells a new user what to do when there are no runs', async () => {
    listRunPage.mockResolvedValue(page([]))
    render(<RunsView onNavigateToRun={vi.fn()} />)
    const title = await screen.findByText('No runs yet')
    expect(within(title.parentElement!).getByText(/send it a message/i)).toBeInTheDocument()
  })

  it('requests each page as it is opened, 10 newest by default', async () => {
    const all = [run('live-new', 'Running'), ...Array.from({ length: 25 }, (_, i) => past(`past-${i}`, 'Succeeded'))]
    listRunPage.mockImplementation(async ({ limit, offset }: { limit: number; offset: number }) =>
      page(all.slice(offset, offset + limit), all.length))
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
    expect(screen.getByText('2 of 3')).toBeInTheDocument()
    expect(listRunPage).toHaveBeenLastCalledWith(expect.objectContaining({ limit: 10, offset: 10 }))

    await userEvent.selectOptions(size, '50')
    expect(await screen.findByRole('button', { name: 'View run past-24' })).toBeInTheDocument()
    expect(rows()).toHaveLength(26)
    expect(screen.getByText('1 of 1')).toBeInTheDocument()
  })
})
