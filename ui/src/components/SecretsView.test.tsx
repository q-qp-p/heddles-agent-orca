import { describe, it, expect, vi, beforeEach } from 'vitest'
import { render, screen, fireEvent, waitFor } from '@testing-library/react'
import { SecretsView } from './SecretsView'

const fetchMock = vi.fn()
vi.stubGlobal('fetch', fetchMock)

vi.mock('../lib/access', () => ({
  useRoles: () => ['viewer', 'runner', 'builder'],
}))

vi.mock('../api/fleet', () => ({
  getMe: vi.fn().mockResolvedValue({
    userId: 'friend@example.com',
    groups: [],
    tenant: { id: 'tnt-1', name: 'steiger' },
    workspaces: [{ name: 'steiger', namespace: 'tenant-steiger', primary: true }],
    roles: ['viewer', 'runner', 'builder'],
  }),
}))

function jsonResp(body: unknown, status = 200) {
  return new Response(JSON.stringify(body), {
    status,
    headers: { 'Content-Type': 'application/json' },
  })
}

describe('SecretsView', () => {
  beforeEach(() => {
    fetchMock.mockReset()
  })

  it('lists managed secrets and creates a new write-only secret', async () => {
    fetchMock
      .mockResolvedValueOnce(jsonResp({ secrets: [{ name: 'existing-key', namespace: 'tenant-steiger', keys: ['api-key'], referencedBy: ['ModelProvider/openai'] }] }))
      .mockResolvedValueOnce(jsonResp({ name: 'anthropic-key', namespace: 'tenant-steiger', keys: ['api-key'] }, 201))
      .mockResolvedValueOnce(jsonResp({ secrets: [
        { name: 'anthropic-key', namespace: 'tenant-steiger', keys: ['api-key'] },
        { name: 'existing-key', namespace: 'tenant-steiger', keys: ['api-key'], referencedBy: ['ModelProvider/openai'] },
      ] }))

    render(<SecretsView />)
    expect(await screen.findByText('existing-key')).toBeInTheDocument()
    expect(screen.getByText('used by ModelProvider/openai')).toBeInTheDocument()

    fireEvent.change(screen.getByPlaceholderText('openai-api-key'), { target: { value: 'anthropic-key' } })
    fireEvent.change(screen.getByPlaceholderText('sk-...'), { target: { value: 'sk-ant-123' } })
    fireEvent.click(screen.getByRole('button', { name: 'Save secret' }))

    await waitFor(() => {
      expect(fetchMock).toHaveBeenCalledWith(
        '/api/secrets/tenant-steiger/anthropic-key',
        expect.objectContaining({ method: 'PUT' }),
      )
    })
    expect(await screen.findByText(/Saved tenant-steiger\/anthropic-key/)).toBeInTheDocument()
  })

  it('deletes a managed secret', async () => {
    fetchMock
      .mockResolvedValueOnce(jsonResp({ secrets: [{ name: 'old-key', namespace: 'tenant-steiger', keys: ['api-key'] }] }))
      .mockResolvedValueOnce(jsonResp({ status: 'deleted' }))
      .mockResolvedValueOnce(jsonResp({ secrets: [] }))

    render(<SecretsView />)
    expect(await screen.findByText('old-key')).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: 'Delete' }))

    await waitFor(() => {
      expect(fetchMock).toHaveBeenCalledWith(
        '/api/secrets/tenant-steiger/old-key',
        expect.objectContaining({ method: 'DELETE' }),
      )
    })
    expect(await screen.findByText(/Deleted tenant-steiger\/old-key/)).toBeInTheDocument()
  })
})
