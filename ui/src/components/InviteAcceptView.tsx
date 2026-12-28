/**
 * Invite acceptance landing page (/invite/:token).
 * Previews the invite, prompts sign-in if unauthenticated, and accepts the invite
 * before redirecting the user straight into the Quickstart setup wizard.
 */
import { useEffect, useState, type CSSProperties } from 'react'
import { useNavigate, useParams } from 'react-router'
import { acceptInvite, previewInvite, type InvitePreview } from '../api/invites'
import { DESIGN, ds } from '../lib/designSystem'
import { Page, PageHeader } from '../lib/layout'
import { DSButton, DSChip } from '../lib/primitives'
import { ROUTES } from '../lib/routes'

export function InviteAcceptView() {
  const { token = '' } = useParams()
  const navigate = useNavigate()
  const [preview, setPreview] = useState<InvitePreview | null>(null)
  const [error, setError] = useState('')
  const [busy, setBusy] = useState(false)

  useEffect(() => {
    let live = true
    if (!token) { setError('Missing invite token.'); return }
    previewInvite(token)
      .then((p) => { if (live) { setPreview(p); setError('') } })
      .catch((e: unknown) => { if (live) setError(e instanceof Error ? e.message : String(e)) })
    return () => { live = false }
  }, [token])

  async function handleAccept() {
    setBusy(true)
    setError('')
    try {
      await acceptInvite(token)
      navigate(ROUTES.quickstart, { replace: true })
    } catch (e: unknown) {
      setError(e instanceof Error ? e.message : String(e))
    } finally {
      setBusy(false)
    }
  }

  return (
    <Page>
      <PageHeader title="Workspace invite" description="Accept your invite to join an agent-orca workspace." compactOnMobile />
      <div style={{ padding: '0 24px 32px', maxWidth: 520 }}>
        <div style={card}>
          {error && <div role="alert" style={errorBox}>{error}</div>}
          {!preview && !error && <div style={{ color: ds.textMuted, fontSize: 13 }}>Loading invite…</div>}
          {preview && (
            <>
              <div style={{ display: 'flex', gap: 8, alignItems: 'center', flexWrap: 'wrap' }}>
                <strong style={{ fontSize: 16 }}>
                  {preview.newTenant ? 'Personal workspace' : `Join ${preview.tenant}`}
                </strong>
                <DSChip size="sm" variant="info">{preview.role}</DSChip>
                <DSChip size="sm" variant={preview.valid ? 'success' : 'error'}>
                  {preview.valid ? 'Valid' : 'Unavailable'}
                </DSChip>
              </div>
              {!preview.valid ? (
                <p style={muted}>{preview.reason || 'This invite is no longer valid.'}</p>
              ) : !preview.authenticated ? (
                <>
                  <p style={muted}>Sign in first to claim this invite.</p>
                  <div>
                    <a href={`/oauth/login?next=${encodeURIComponent(`/invite/${token}`)}`} style={primaryLink}>
                      Sign in to accept
                    </a>
                  </div>
                </>
              ) : (
                <>
                  <p style={muted}>
                    Signed in as <strong>{preview.user}</strong>. Accepting will grant you <code>{preview.role}</code> access
                    {preview.newTenant ? ' in a new personal workspace.' : ` in ${preview.tenant}.`}
                  </p>
                  <div>
                    <DSButton type="button" variant="primary" disabled={busy} onClick={() => void handleAccept()}>
                      {busy ? 'Activating workspace…' : 'Accept & enter workspace'}
                    </DSButton>
                  </div>
                </>
              )}
            </>
          )}
        </div>
      </div>
    </Page>
  )
}

const card: CSSProperties = {
  display: 'flex', flexDirection: 'column', gap: 14, padding: 20,
  background: ds.surface, border: '1px solid var(--ds-border)', borderRadius: DESIGN.radii.xl,
  boxShadow: 'var(--ds-card-shadow)',
}
const muted: CSSProperties = { margin: 0, fontSize: 13, color: ds.textSecondary, lineHeight: 1.5 }
const errorBox: CSSProperties = {
  padding: '10px 12px', borderRadius: DESIGN.radii.md, border: `1px solid ${ds.error}`, color: ds.error, fontSize: 13,
}
const primaryLink: CSSProperties = {
  display: 'inline-block', padding: '8px 16px', fontSize: 13, fontWeight: 600,
  borderRadius: DESIGN.radii.md, textDecoration: 'none', background: ds.accent, color: '#fff',
}
