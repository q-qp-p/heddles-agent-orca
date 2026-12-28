/**
 * Settings -> Invites (/settings/invites).
 * Lets tenant admins generate expiring invite links to join an existing tenant
 * or provision a new personal workspace, list active invites, and revoke unused ones.
 */
import { useEffect, useState, type CSSProperties, type FormEvent } from 'react'
import { createInvite, listInvites, revokeInvite, type InviteSummary } from '../api/invites'
import { DESIGN, ds } from '../lib/designSystem'
import { ICON } from '../lib/icons'
import { EmptyState, Page, PageHeader } from '../lib/layout'
import { DSButton, DSChip } from '../lib/primitives'
import { useViewport } from '../lib/viewport'

export function InvitesView() {
  const { isPhone } = useViewport()
  const [invites, setInvites] = useState<InviteSummary[] | null>(null)
  const [error, setError] = useState('')
  const [busy, setBusy] = useState(false)

  const [mode, setMode] = useState<'join' | 'new'>('join')
  const [tenant, setTenant] = useState('')
  const [role, setRole] = useState('builder')
  const [expiresIn, setExpiresIn] = useState('24h')
  const [maxUses, setMaxUses] = useState('1')
  const [budget, setBudget] = useState('')
  const [createdURL, setCreatedURL] = useState('')
  const [copied, setCopied] = useState(false)

  async function reload() {
    try {
      const list = await listInvites()
      setInvites(list)
      setError('')
    } catch (e: unknown) {
      setError(e instanceof Error ? e.message : String(e))
    }
  }

  useEffect(() => { void reload() }, [])

  async function handleCreate(e: FormEvent) {
    e.preventDefault()
    setError('')
    setCreatedURL('')
    setBusy(true)
    try {
      const res = await createInvite({
        tenant: mode === 'join' ? tenant.trim() : undefined,
        newTenant: mode === 'new',
        role: mode === 'new' ? 'admin' : role,
        expiresIn: expiresIn.trim() || '24h',
        maxUses: Number.parseInt(maxUses, 10) || 1,
        budgetPerDayUSD: mode === 'new' && budget.trim() ? budget.trim() : undefined,
      })
      const origin = typeof window !== 'undefined' ? window.location.origin : ''
      setCreatedURL(`${origin}${res.url}`)
      await reload()
    } catch (err: unknown) {
      setError(err instanceof Error ? err.message : String(err))
    } finally {
      setBusy(false)
    }
  }

  async function handleRevoke(id: string) {
    setError('')
    try {
      await revokeInvite(id)
      await reload()
    } catch (err: unknown) {
      setError(err instanceof Error ? err.message : String(err))
    }
  }

  function copyLink() {
    navigator.clipboard?.writeText(createdURL).then(() => {
      setCopied(true)
      setTimeout(() => setCopied(false), 2000)
    }).catch(() => {})
  }

  return (
    <Page>
      <PageHeader
        title="Invites"
        description="Create expiring invite links so new users can join a tenant or provision a personal workspace without manual IdP edits."
        compactOnMobile
      />
      <div style={{ padding: isPhone ? '0 16px 32px' : '0 24px 32px', maxWidth: 820, display: 'flex', flexDirection: 'column', gap: 18 }}>
        {error && <div role="alert" style={errorBox}>{error}</div>}

        <form onSubmit={handleCreate} style={card}>
          <h2 style={heading}>Create invite link</h2>
          <div style={{ display: 'flex', gap: 8, flexWrap: 'wrap' }}>
            <button type="button" onClick={() => setMode('join')} aria-pressed={mode === 'join'} style={mode === 'join' ? modeActive : modeBtn}>
              Join existing tenant
            </button>
            <button type="button" onClick={() => setMode('new')} aria-pressed={mode === 'new'} style={mode === 'new' ? modeActive : modeBtn}>
              New personal workspace
            </button>
          </div>

          <div style={{ display: 'grid', gridTemplateColumns: isPhone ? '1fr' : '1fr 1fr', gap: 12 }}>
            {mode === 'join' ? (
              <>
                <label style={field}>
                  <span style={label}>Tenant name (blank = current tenant)</span>
                  <input value={tenant} onChange={(e) => setTenant(e.target.value)} placeholder="e.g. team-alpha" style={input} />
                </label>
                <label style={field}>
                  <span style={label}>Role</span>
                  <select value={role} onChange={(e) => setRole(e.target.value)} style={input}>
                    <option value="builder">builder</option>
                    <option value="admin">admin</option>
                    <option value="runner">runner</option>
                    <option value="viewer">viewer</option>
                  </select>
                </label>
              </>
            ) : (
              <label style={field}>
                <span style={label}>Daily USD budget cap (optional)</span>
                <input value={budget} onChange={(e) => setBudget(e.target.value)} placeholder="e.g. 5.00" style={input} />
              </label>
            )}
            <label style={field}>
              <span style={label}>Expires in</span>
              <input value={expiresIn} onChange={(e) => setExpiresIn(e.target.value)} placeholder="24h" style={input} />
            </label>
            <label style={field}>
              <span style={label}>Max uses</span>
              <input type="number" min={1} max={100} value={maxUses} onChange={(e) => setMaxUses(e.target.value)} style={input} />
            </label>
          </div>

          <div>
            <DSButton type="submit" variant="primary" disabled={busy}>
              {busy ? 'Creating…' : 'Generate invite link'}
            </DSButton>
          </div>

          {createdURL && (
            <div style={createdBox} role="status">
              <div style={{ fontWeight: 600, fontSize: 12, marginBottom: 6 }}>One-time invite link (copy now — never shown again):</div>
              <div style={{ display: 'flex', gap: 8, alignItems: 'center', flexWrap: 'wrap' }}>
                <code style={{ fontSize: 12, wordBreak: 'break-all', flex: 1 }}>{createdURL}</code>
                <DSButton type="button" variant="secondary" onClick={copyLink}>{copied ? 'Copied' : 'Copy'}</DSButton>
              </div>
            </div>
          )}
        </form>

        <div style={card}>
          <h2 style={heading}>Existing invites</h2>
          {!invites ? (
            <div style={{ color: ds.textMuted, fontSize: 13 }}>Loading invites…</div>
          ) : invites.length === 0 ? (
            <EmptyState icon={ICON.agent} title="No invites yet">
              Generate an invite link above to onboard a teammate without editing your identity provider.
            </EmptyState>
          ) : (
            <div style={{ display: 'flex', flexDirection: 'column', gap: 10 }}>
              {invites.map((inv) => {
                const status = inv.revoked ? 'Revoked' : inv.expired ? 'Expired' : inv.exhausted ? 'Used' : 'Active'
                const variant = status === 'Active' ? 'success' : status === 'Revoked' ? 'error' : 'neutral'
                return (
                  <div key={inv.id} style={row}>
                    <div style={{ display: 'flex', flexDirection: 'column', gap: 4, minWidth: 0 }}>
                      <div style={{ display: 'flex', gap: 8, alignItems: 'center', flexWrap: 'wrap' }}>
                        <strong style={{ fontSize: 13 }}>{inv.newTenant ? 'New personal workspace' : inv.tenant}</strong>
                        <DSChip size="sm" variant="info">{inv.role}</DSChip>
                        <DSChip size="sm" variant={variant}>{status}</DSChip>
                      </div>
                      <div style={{ fontSize: 12, color: ds.textSecondary }}>
                        ID: <code>{inv.id}</code> &middot; Uses: {inv.uses}/{inv.maxUses} &middot; Expires: {inv.expiresAt}
                      </div>
                    </div>
                    {status === 'Active' && (
                      <DSButton type="button" variant="danger" onClick={() => void handleRevoke(inv.id)}>
                        Revoke
                      </DSButton>
                    )}
                  </div>
                )
              })}
            </div>
          )}
        </div>
      </div>
    </Page>
  )
}

const card: CSSProperties = {
  display: 'flex', flexDirection: 'column', gap: 12, padding: 18,
  background: ds.surface, border: '1px solid var(--ds-border)', borderRadius: DESIGN.radii.xl,
  boxShadow: 'var(--ds-card-shadow)',
}
const heading: CSSProperties = { margin: 0, fontSize: 16, fontWeight: 600, color: ds.textPrimary }
const field: CSSProperties = { display: 'flex', flexDirection: 'column', gap: 6 }
const label: CSSProperties = { fontSize: 12, fontWeight: 600, color: ds.textPrimary }
const input: CSSProperties = {
  padding: '8px 10px', fontSize: 13, borderRadius: DESIGN.radii.md,
  border: '1px solid var(--ds-border)', background: ds.bg, color: ds.textPrimary,
}
const modeBtn: CSSProperties = {
  padding: '6px 12px', fontSize: 12, borderRadius: DESIGN.radii.md, cursor: 'pointer',
  border: '1px solid var(--ds-border)', background: ds.bg, color: ds.textPrimary,
}
const modeActive: CSSProperties = { ...modeBtn, background: ds.accent, borderColor: ds.accent, color: '#fff' }
const errorBox: CSSProperties = {
  padding: '10px 12px', borderRadius: DESIGN.radii.md, border: `1px solid ${ds.error}`, color: ds.error, fontSize: 13,
}
const createdBox: CSSProperties = {
  padding: 12, borderRadius: DESIGN.radii.md, border: `1px solid ${ds.accent}`, background: ds.bg, color: ds.textPrimary,
}
const row: CSSProperties = {
  display: 'flex', justifyContent: 'space-between', alignItems: 'center', gap: 12, flexWrap: 'wrap',
  padding: 12, borderRadius: DESIGN.radii.md, border: '1px solid var(--ds-border)', background: ds.bg,
}
