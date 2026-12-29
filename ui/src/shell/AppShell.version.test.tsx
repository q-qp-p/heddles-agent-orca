import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import { render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { MemoryRouter, Route, Routes } from 'react-router'

vi.mock('../api/sse', () => ({
  getSystemStatus: vi.fn(() => Promise.resolve({ stateConfigured: true })),
  listApprovals: vi.fn(() => Promise.resolve([])),
}))
vi.mock('../api/fleet', () => ({
  getMe: () => Promise.resolve({ userId: '', groups: [], tenant: null, workspaces: [], roles: [] }),
}))

import { AppShell } from './AppShell'
import { NamespaceProvider } from '../lib/namespace'
import { resetBuildVersionCache } from '../lib/version'

function setWidth(width: number) {
  Object.defineProperty(window, 'matchMedia', {
    value: (query: string) => {
      const m = /\(max-width:\s*(\d+)px\)/.exec(query)
      return {
        matches: m ? width <= Number(m[1]) : false, media: query,
        addEventListener: () => {}, removeEventListener: () => {},
        addListener: () => {}, removeListener: () => {}, dispatchEvent: () => false,
      }
    },
    configurable: true, writable: true,
  })
}

function renderShell() {
  return render(
    <MemoryRouter initialEntries={['/']}>
      <NamespaceProvider>
        <Routes>
          <Route element={<AppShell />}>
            <Route index element={<div>page:home</div>} />
          </Route>
        </Routes>
      </NamespaceProvider>
    </MemoryRouter>,
  )
}

describe('AppShell build version', () => {
  const originalMatchMedia = window.matchMedia
  beforeEach(() => {
    resetBuildVersionCache()
    vi.stubGlobal('fetch', vi.fn((url: string) =>
      Promise.resolve(url === '/api/version'
        ? { ok: true, json: () => Promise.resolve({ version: 'v0.28.0' }) }
        : { ok: false, json: () => Promise.resolve({}) })))
  })
  afterEach(() => {
    vi.unstubAllGlobals()
    Object.defineProperty(window, 'matchMedia', { value: originalMatchMedia, configurable: true, writable: true })
  })

  it('shows the version beside the logo on desktop, once', async () => {
    setWidth(1440)
    renderShell()
    expect(await screen.findByTestId('build-version')).toHaveTextContent(/^v0\.28\.0$/)
  })

  it('shows it in the header on a tablet', async () => {
    setWidth(800)
    renderShell()
    expect(await screen.findByTestId('build-version')).toHaveTextContent(/^v0\.28\.0$/)
  })

  it('keeps it out of the phone header and puts it in the drawer and account menu', async () => {
    setWidth(390)
    renderShell()
    await screen.findByText('page:home')
    await waitFor(() => expect(fetch).toHaveBeenCalledWith('/api/version', expect.anything()))
    expect(screen.queryByTestId('build-version')).not.toBeInTheDocument()

    await userEvent.click(screen.getByRole('button', { name: 'Account menu' }))
    expect(await screen.findByTestId('menu-version')).toHaveTextContent('agent-orca v0.28.0')
    await userEvent.keyboard('{Escape}')

    await userEvent.click(screen.getByRole('button', { name: 'Open navigation' }))
    expect(await screen.findByTestId('drawer-version')).toHaveTextContent('agent-orca v0.28.0')
  })

  it('shows nothing when the version is unavailable', async () => {
    setWidth(1440)
    vi.stubGlobal('fetch', vi.fn(() => Promise.reject(new Error('down'))))
    renderShell()
    await screen.findByText('page:home')
    expect(screen.queryByTestId('build-version')).not.toBeInTheDocument()
  })
})
