import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import { MemoryRouter } from 'react-router'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { InvitesView } from './InvitesView'

const listInvitesMock = vi.fn()
const createInviteMock = vi.fn()
const revokeInviteMock = vi.fn()

vi.mock('../api/invites', () => ({
  listInvites: () => listInvitesMock(),
  createInvite: (...args: unknown[]) => createInviteMock(...args),
  revokeInvite: (...args: unknown[]) => revokeInviteMock(...args),
}))

describe('InvitesView', () => {
  beforeEach(() => {
    listInvitesMock.mockReset()
    createInviteMock.mockReset()
    revokeInviteMock.mockReset()
    listInvitesMock.mockResolvedValue([])
    createInviteMock.mockResolvedValue({
      invite: { id: 'inv_1', tenant: 'team-a', role: 'builder', maxUses: 1, uses: 0, expiresAt: '2026-12-30T00:00:00Z', createdAt: '2026-12-28T00:00:00Z' },
      token: 'tok-abc',
      url: '/invite/tok-abc',
    })
    revokeInviteMock.mockResolvedValue(undefined)
  })

  it('creates an invite and shows the one-time link', async () => {
    render(
      <MemoryRouter>
        <InvitesView />
      </MemoryRouter>,
    )

    fireEvent.change(screen.getByLabelText(/Tenant name/i), { target: { value: 'team-a' } })
    fireEvent.click(screen.getByRole('button', { name: /Generate invite link/i }))

    await waitFor(() => expect(screen.getByText(/\/invite\/tok-abc/)).toBeInTheDocument())
    expect(createInviteMock).toHaveBeenCalledWith(expect.objectContaining({
      tenant: 'team-a',
      newTenant: false,
      role: 'builder',
    }))
  })

  it('lists and revokes active invites', async () => {
    listInvitesMock.mockResolvedValue([{
      id: 'inv_9',
      tenant: 'team-a',
      role: 'builder',
      maxUses: 1,
      uses: 0,
      expiresAt: '2026-12-30T00:00:00Z',
      createdAt: '2026-12-28T00:00:00Z',
    }])

    render(
      <MemoryRouter>
        <InvitesView />
      </MemoryRouter>,
    )

    const revokeBtn = await screen.findByRole('button', { name: /Revoke/i })
    fireEvent.click(revokeBtn)
    await waitFor(() => expect(revokeInviteMock).toHaveBeenCalledWith('inv_9'))
  })
})
