import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import { render, screen, waitFor } from '@testing-library/react'
import { formatVersion, resetBuildVersionCache, useBuildVersion } from './version'

describe('formatVersion', () => {
  it.each([
    ['dev', 'dev'],
    ['', 'dev'],
    [undefined, 'dev'],
    [null, 'dev'],
    ['v0.28.0', 'v0.28.0'],
    ['0.28.0', 'v0.28.0'],
    ['0.28.0-rc.1', 'v0.28.0-rc.1'],
    ['0.0.0-pr370-abc1234', '0.0.0-pr370-abc1234'],
  ])('%s -> %s', (raw, want) => {
    expect(formatVersion(raw)).toBe(want)
  })

  it('never doubles the v', () => {
    expect(formatVersion('v0.28.0')).not.toMatch(/^vv/)
    expect(formatVersion('dev')).not.toBe('vdev')
  })
})

function Probe() {
  return <span data-testid="v">{useBuildVersion()}</span>
}

describe('useBuildVersion', () => {
  beforeEach(() => resetBuildVersionCache())
  afterEach(() => vi.unstubAllGlobals())

  it('shows the formatted version from /api/version', async () => {
    vi.stubGlobal('fetch', vi.fn(() => Promise.resolve({ ok: true, json: () => Promise.resolve({ version: '0.28.0' }) })))
    render(<Probe />)
    await waitFor(() => expect(screen.getByTestId('v').textContent).toBe('v0.28.0'))
  })

  it('stays empty when the endpoint fails', async () => {
    const f = vi.fn(() => Promise.reject(new Error('down')))
    vi.stubGlobal('fetch', f)
    render(<Probe />)
    await waitFor(() => expect(f).toHaveBeenCalled())
    expect(screen.getByTestId('v').textContent).toBe('')
  })
})
