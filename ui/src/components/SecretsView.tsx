/**
 * SecretsView — self-service write-only tenant Secrets (/settings/secrets).
 * Builders and admins can create, rotate, and delete UI-managed Secrets in their
 * tenant namespaces without kubectl or Git. Secret values are never displayed.
 */
import { useCallback, useEffect, useState, type FormEvent } from 'react'
import { deleteSecret, listSecrets, putSecret, type ManagedSecret } from '../api/secrets'
import { getMe } from '../api/fleet'
import { useRoles } from '../lib/access'
import { ds } from '../lib/designSystem'
import { DSButton, DSChip } from '../lib/primitives'
import { EmptyState } from '../lib/layout'
import { ICON } from '../lib/icons'

export function SecretsView() {
  const roles = useRoles()
  const canEdit = roles === null || roles.includes('builder') || roles.includes('admin')

  const [namespaces, setNamespaces] = useState<string[]>([])
  const [secrets, setSecrets] = useState<ManagedSecret[] | null>(null)
  const [namespace, setNamespace] = useState('')
  const [name, setName] = useState('')
  const [keyName, setKeyName] = useState('api-key')
  const [value, setValue] = useState('')
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const [notice, setNotice] = useState('')

  useEffect(() => {
    let live = true
    getMe()
      .then((me) => {
        if (!live) return
        const nsList = (me.workspaces ?? []).map((w) => w.namespace)
        setNamespaces(nsList)
        if (nsList.length > 0) setNamespace((prev) => prev || nsList[0])
      })
      .catch(() => {})
    return () => { live = false }
  }, [])

  const load = useCallback(() => {
    let live = true
    listSecrets()
      .then((items) => { if (live) { setSecrets(items); setError('') } })
      .catch((e: unknown) => {
        if (live) {
          setError(e instanceof Error ? e.message : 'Failed to load secrets')
          setSecrets((old) => old ?? [])
        }
      })
    return () => { live = false }
  }, [])

  useEffect(() => load(), [load])

  const onSave = async (ev: FormEvent) => {
    ev.preventDefault()
    const targetNS = namespace.trim()
    const targetName = name.trim()
    const targetKey = keyName.trim()
    if (!targetNS || !targetName || !targetKey || !value) return
    setBusy(true); setError(''); setNotice('')
    try {
      const saved = await putSecret(targetNS, targetName, { [targetKey]: value })
      setValue('')
      setNotice(`Saved ${saved.namespace}/${saved.name} (${saved.keys.join(', ')}).`)
      load()
    } catch (e: unknown) {
      setError(e instanceof Error ? e.message : 'Failed to save secret')
    } finally {
      setBusy(false)
    }
  }

  const onDelete = async (sec: ManagedSecret) => {
    setBusy(true); setError(''); setNotice('')
    try {
      await deleteSecret(sec.namespace, sec.name)
      setNotice(`Deleted ${sec.namespace}/${sec.name}.`)
      load()
    } catch (e: unknown) {
      setError(e instanceof Error ? e.message : 'Failed to delete secret')
    } finally {
      setBusy(false)
    }
  }

  return (
    <div style={{ flex: 1, overflowY: 'auto', padding: '16px 24px 32px', maxWidth: 880 }}>
      <p style={{ margin: '0 0 16px', fontSize: 13, color: ds.textMuted }}>
        Store API keys and tokens for ModelProviders and MCPServers in your tenant namespace.
        Values are write-only and are never returned after saving.
      </p>

      {error && <p role="alert" style={{ margin: '0 0 12px', fontSize: 13, color: ds.error }}>{error}</p>}
      {notice && <p role="status" style={{ margin: '0 0 12px', fontSize: 13, color: ds.success }}>{notice}</p>}

      {canEdit && (
        <form onSubmit={onSave} style={cardStyle}>
          <div style={{ fontWeight: 600, fontSize: 14, marginBottom: 12 }}>Add or rotate secret</div>
          <div style={{ display: 'grid', gridTemplateColumns: 'repeat(auto-fit, minmax(180px, 1fr))', gap: 10 }}>
            <label style={labelStyle}>
              Namespace
              {namespaces.length > 0 ? (
                <select value={namespace} onChange={(e) => setNamespace(e.target.value)} style={inputStyle}>
                  {namespaces.map((ns) => <option key={ns} value={ns}>{ns}</option>)}
                </select>
              ) : (
                <input
                  value={namespace}
                  onChange={(e) => setNamespace(e.target.value)}
                  placeholder="tenant-name"
                  required
                  style={inputStyle}
                />
              )}
            </label>
            <label style={labelStyle}>
              Secret name
              <input
                value={name}
                onChange={(e) => setName(e.target.value)}
                placeholder="openai-api-key"
                required
                style={inputStyle}
              />
            </label>
            <label style={labelStyle}>
              Key
              <input
                value={keyName}
                onChange={(e) => setKeyName(e.target.value)}
                placeholder="api-key"
                required
                style={inputStyle}
              />
            </label>
            <label style={labelStyle}>
              Value (write-only)
              <input
                type="password"
                autoComplete="off"
                value={value}
                onChange={(e) => setValue(e.target.value)}
                placeholder="sk-..."
                required
                style={inputStyle}
              />
            </label>
          </div>
          <div style={{ marginTop: 12 }}>
            <DSButton
              type="submit"
              variant="primary"
              disabled={busy || !namespace.trim() || !name.trim() || !keyName.trim() || !value}
            >
              {busy ? 'Saving…' : 'Save secret'}
            </DSButton>
          </div>
        </form>
      )}

      {secrets === null ? (
        <p style={{ fontSize: 13, color: ds.textMuted }}>Loading secrets…</p>
      ) : secrets.length === 0 ? (
        <EmptyState icon={ICON.mcpserver} title="No managed secrets yet">
          Add an API key above, then reference its name and key in a ModelProvider or MCPServer.
        </EmptyState>
      ) : (
        <div style={{ display: 'flex', flexDirection: 'column', gap: 10 }}>
          {secrets.map((sec) => (
            <div key={`${sec.namespace}/${sec.name}`} style={cardStyle}>
              <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center', gap: 12, flexWrap: 'wrap' }}>
                <div>
                  <div style={{ fontWeight: 600, fontSize: 14 }}>
                    {sec.name} <span style={{ fontWeight: 400, color: ds.textMuted }}>({sec.namespace})</span>
                  </div>
                  <div style={{ display: 'flex', gap: 6, flexWrap: 'wrap', marginTop: 6 }}>
                    {sec.keys.map((k) => <DSChip key={k}>{k}</DSChip>)}
                    {(sec.referencedBy ?? []).map((ref) => <DSChip key={ref}>used by {ref}</DSChip>)}
                  </div>
                  {sec.updatedAt && (
                    <div style={{ fontSize: 12, color: ds.textMuted, marginTop: 6 }}>
                      Updated {sec.updatedAt}{sec.updatedBy ? ` by ${sec.updatedBy}` : ''}
                    </div>
                  )}
                </div>
                {canEdit && (
                  <div style={{ display: 'flex', gap: 8 }}>
                    <DSButton
                      type="button"
                      variant="ghost"
                      onClick={() => { setNamespace(sec.namespace); setName(sec.name); setKeyName(sec.keys[0] ?? 'api-key') }}
                    >
                      Rotate
                    </DSButton>
                    <DSButton type="button" variant="ghost" disabled={busy} onClick={() => onDelete(sec)}>
                      Delete
                    </DSButton>
                  </div>
                )}
              </div>
            </div>
          ))}
        </div>
      )}
    </div>
  )
}

const cardStyle = {
  border: `1px solid ${ds.border}`,
  borderRadius: 8,
  padding: 14,
  marginBottom: 12,
  background: ds.surface,
}

const labelStyle = {
  display: 'flex',
  flexDirection: 'column' as const,
  gap: 4,
  fontSize: 12,
  color: ds.textMuted,
}

const inputStyle = {
  padding: '6px 8px',
  borderRadius: 6,
  border: `1px solid ${ds.border}`,
  background: ds.bg,
  color: ds.textPrimary,
  fontSize: 13,
}
