/**
 * Guided first-run onboarding wizard (/build/quickstart).
 * Walks a new tenant user through:
 *   1. Connecting an LLM model (Secret + ModelProvider + default ModelSelector in one submit)
 *   2. Creating a starter Agent (or skipping straight to MCP)
 *   3. Connecting an MCP client / opening the new agent
 */
import { useEffect, useState, type CSSProperties, type FormEvent } from 'react'
import { Link } from 'react-router'
import { createResource, getBuilderOptions, type OptionItem } from '../api/builder'
import { getMe } from '../api/fleet'
import { putSecret } from '../api/secrets'
import { DESIGN, ds } from '../lib/designSystem'
import { Page, PageHeader } from '../lib/layout'
import { useNamespace } from '../lib/namespace'
import { DSButton, DSChip } from '../lib/primitives'
import { agentDetailsPath, buildPath, ROUTES } from '../lib/routes'
import { useViewport } from '../lib/viewport'

const API_VERSION = 'agentorca.agentorca.io/v1alpha1'
const DEFAULT_AGENT_IMAGE = 'ghcr.io/heddles/agent-orca/openai-reference:latest'
const DNS_LABEL_RE = /^[a-z0-9]([-a-z0-9]*[a-z0-9])?$/

interface ProviderPreset {
  id: string
  label: string
  defaultName: string
  defaultModel: string
  needsBaseURL?: boolean
  keyPlaceholder: string
  capabilities: string[]
}

const PROVIDER_PRESETS: ProviderPreset[] = [
  {
    id: 'anthropic',
    label: 'Anthropic',
    defaultName: 'claude-sonnet',
    defaultModel: 'anthropic/claude-sonnet-4-6',
    keyPlaceholder: 'sk-ant-...',
    capabilities: ['reasoning', 'code'],
  },
  {
    id: 'openai',
    label: 'OpenAI',
    defaultName: 'gpt-4o',
    defaultModel: 'openai/gpt-4o',
    keyPlaceholder: 'sk-...',
    capabilities: ['reasoning', 'code'],
  },
  {
    id: 'gemini',
    label: 'Google Gemini',
    defaultName: 'gemini-flash',
    defaultModel: 'gemini/gemini-2.5-flash',
    keyPlaceholder: 'AIza...',
    capabilities: ['fast', 'reasoning'],
  },
  {
    id: 'custom',
    label: 'OpenAI-compatible',
    defaultName: 'local-llm',
    defaultModel: 'openai/llama3.2',
    needsBaseURL: true,
    keyPlaceholder: 'Optional for local servers',
    capabilities: ['fast'],
  },
]

interface AgentPreset {
  id: string
  label: string
  defaultName: string
  description: string
  prompt: string
}

const AGENT_PRESETS: AgentPreset[] = [
  {
    id: 'assistant',
    label: 'General Assistant',
    defaultName: 'assistant',
    description: 'Concise general-purpose helper for Q&A, drafting, and summaries.',
    prompt: 'You are a concise, accurate, and helpful assistant.',
  },
  {
    id: 'coder',
    label: 'Code Helper',
    defaultName: 'code-helper',
    description: 'Focused on code review, debugging, and writing clean implementations.',
    prompt: 'You are a senior software engineer. Give clear, direct technical answers with minimal boilerplate.',
  },
  {
    id: 'researcher',
    label: 'Research Assistant',
    defaultName: 'researcher',
    description: 'Synthesizes findings, compares trade-offs, and structures reports.',
    prompt: 'You are a thorough research analyst. Structure findings clearly and note assumptions or gaps.',
  },
]

export function OnboardingWizard() {
  const { namespace: activeNamespace } = useNamespace()
  const { isPhone } = useViewport()
  const [step, setStep] = useState<1 | 2 | 3>(1)
  const [workspaces, setWorkspaces] = useState<string[]>([])
  const [existingSelectors, setExistingSelectors] = useState<OptionItem[]>([])
  const [ns, setNs] = useState(activeNamespace || '')

  // Step 1: Model state
  const [presetId, setPresetId] = useState(PROVIDER_PRESETS[0].id)
  const [providerName, setProviderName] = useState(PROVIDER_PRESETS[0].defaultName)
  const [litellmModel, setLitellmModel] = useState(PROVIDER_PRESETS[0].defaultModel)
  const [baseURL, setBaseURL] = useState('')
  const [apiKey, setApiKey] = useState('')
  const [selectorName, setSelectorName] = useState('default')
  const [createdProvider, setCreatedProvider] = useState('')

  // Step 2: Agent state
  const [agentPresetId, setAgentPresetId] = useState(AGENT_PRESETS[0].id)
  const [agentName, setAgentName] = useState(AGENT_PRESETS[0].defaultName)
  const [systemPrompt, setSystemPrompt] = useState(AGENT_PRESETS[0].prompt)
  const [createdAgent, setCreatedAgent] = useState('')

  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const [copied, setCopied] = useState(false)

  useEffect(() => {
    let live = true
    Promise.all([
      getMe().catch(() => null),
      getBuilderOptions().catch(() => null),
    ]).then(([me, opts]) => {
      if (!live) return
      const list = me?.workspaces?.map((w) => w.namespace) ?? []
      setWorkspaces(list)
      if (!ns) {
        setNs(activeNamespace || list[0] || '')
      }
      const selectors = opts?.modelSelectors ?? []
      setExistingSelectors(selectors)
      if (selectors.length > 0 && !selectors.some((s) => s.name === 'default')) {
        setSelectorName(selectors[0].name)
      }
    })
    return () => { live = false }
  }, [activeNamespace, ns])

  const preset = PROVIDER_PRESETS.find((p) => p.id === presetId) ?? PROVIDER_PRESETS[0]
  const agentPreset = AGENT_PRESETS.find((p) => p.id === agentPresetId) ?? AGENT_PRESETS[0]
  const selectorsInNs = existingSelectors.filter((s) => !ns || s.namespace === ns)

  function pickProviderPreset(p: ProviderPreset) {
    setPresetId(p.id)
    setProviderName(p.defaultName)
    setLitellmModel(p.defaultModel)
    setBaseURL('')
    setError('')
  }

  function pickAgentPreset(p: AgentPreset) {
    setAgentPresetId(p.id)
    setAgentName(p.defaultName)
    setSystemPrompt(p.prompt)
    setError('')
  }

  async function handleSaveModel(e: FormEvent) {
    e.preventDefault()
    setError('')
    const targetNs = ns.trim()
    const cleanName = providerName.trim()
    const cleanModel = litellmModel.trim()
    const cleanKey = apiKey.trim()

    if (!targetNs) { setError('Workspace namespace is required.'); return }
    if (!DNS_LABEL_RE.test(cleanName)) { setError('Provider name must be lowercase alphanumeric and hyphens.'); return }
    if (!cleanModel) { setError('Model identifier is required.'); return }
    if (!preset.needsBaseURL && !cleanKey) { setError('API key is required.'); return }
    if (preset.needsBaseURL && !baseURL.trim()) { setError('Base URL is required for an OpenAI-compatible endpoint.'); return }

    setBusy(true)
    try {
      const secretName = `${cleanName}-api-key`
      await putSecret(targetNs, secretName, { 'api-key': cleanKey || 'not-required' })
      // Clear secret value from React state immediately after upload.
      setApiKey('')

      const spec: Record<string, unknown> = {
        litellmModel: cleanModel,
        credentialsRef: { name: secretName, key: 'api-key' },
        capabilities: preset.capabilities,
        latencyProfile: 'medium',
      }
      if (preset.needsBaseURL && baseURL.trim()) {
        spec.baseURL = baseURL.trim()
      }

      await createResource('modelproviders', {
        apiVersion: API_VERSION,
        kind: 'ModelProvider',
        metadata: { name: cleanName, namespace: targetNs },
        spec,
      })
      setCreatedProvider(cleanName)

      const defaultExists = selectorsInNs.some((s) => s.name === 'default')
      if (!defaultExists) {
        await createResource('modelselectors', {
          apiVersion: API_VERSION,
          kind: 'ModelSelector',
          metadata: { name: 'default', namespace: targetNs },
          spec: {
            strategy: 'rule-based',
            providers: [{ name: cleanName, weight: 100 }],
          },
        })
        setSelectorName('default')
        setExistingSelectors((prev) => [...prev, { name: 'default', namespace: targetNs }])
      } else {
        setSelectorName('default')
      }

      setStep(2)
    } catch (err: unknown) {
      setError(err instanceof Error ? err.message : String(err))
    } finally {
      setBusy(false)
    }
  }

  async function handleCreateAgent(e: FormEvent) {
    e.preventDefault()
    setError('')
    const targetNs = ns.trim()
    const cleanAgent = agentName.trim()
    const cleanSelector = selectorName.trim()

    if (!targetNs) { setError('Workspace namespace is required.'); return }
    if (!DNS_LABEL_RE.test(cleanAgent)) { setError('Agent name must be lowercase alphanumeric and hyphens.'); return }
    if (!cleanSelector) { setError('ModelSelector is required.'); return }

    setBusy(true)
    try {
      await createResource('agents', {
        apiVersion: API_VERSION,
        kind: 'Agent',
        metadata: { name: cleanAgent, namespace: targetNs },
        spec: {
          modelSelectorRef: cleanSelector,
          systemPrompt: systemPrompt.trim(),
          runtime: {
            ociRef: DEFAULT_AGENT_IMAGE,
            framework: 'openai-compatible',
          },
          routing: {
            description: agentPreset.description,
          },
        },
      })
      setCreatedAgent(cleanAgent)
      setStep(3)
    } catch (err: unknown) {
      setError(err instanceof Error ? err.message : String(err))
    } finally {
      setBusy(false)
    }
  }

  const mcpSnippet = JSON.stringify({
    mcpServers: {
      'agent-orca': {
        command: 'aoctl',
        args: ['mcp', 'serve', '--ui-endpoint', typeof window !== 'undefined' ? window.location.origin : 'https://agent-orca.example.com'],
      },
    },
  }, null, 2)

  function copySnippet() {
    navigator.clipboard?.writeText(mcpSnippet).then(() => {
      setCopied(true)
      setTimeout(() => setCopied(false), 2000)
    }).catch(() => {})
  }

  return (
    <Page>
      <PageHeader
        title="Quickstart setup"
        description="Connect a model, create your first agent, and wire up MCP in a few clicks."
        actions={<Link to={ROUTES.build} style={linkBtn}>Back to Build</Link>}
        compactOnMobile
      />
      <div style={{ padding: isPhone ? '0 16px 32px' : '0 24px 32px', maxWidth: 720 }}>
        {/* Stepper */}
        <div style={{ display: 'flex', gap: 8, flexWrap: 'wrap', marginBottom: 20 }} role="navigation" aria-label="Setup steps">
          <DSChip variant={step === 1 ? 'info' : 'success'} size="sm">1. Connect model</DSChip>
          <DSChip variant={step === 2 ? 'info' : step > 2 ? 'success' : 'neutral'} size="sm">2. Create agent</DSChip>
          <DSChip variant={step === 3 ? 'info' : 'neutral'} size="sm">3. Connect MCP</DSChip>
        </div>

        {error && (
          <div role="alert" style={errorBox}>
            {error}
          </div>
        )}

        {step === 1 && (
          <form onSubmit={handleSaveModel} style={card}>
            <h2 style={heading}>1. Connect a model</h2>
            <p style={muted}>
              Your API key is stored as a write-only Kubernetes Secret in your workspace and is never shown back.
              This step creates the Secret, a <code>ModelProvider</code>, and a <code>default</code> <code>ModelSelector</code>.
            </p>

            {workspaces.length > 1 && (
              <label style={field}>
                <span style={label}>Workspace namespace</span>
                <select value={ns} onChange={(e) => setNs(e.target.value)} style={input}>
                  {workspaces.map((w) => <option key={w} value={w}>{w}</option>)}
                </select>
              </label>
            )}

            <div style={field}>
              <span style={label}>Provider</span>
              <div style={{ display: 'flex', gap: 8, flexWrap: 'wrap' }}>
                {PROVIDER_PRESETS.map((p) => (
                  <button
                    key={p.id}
                    type="button"
                    onClick={() => pickProviderPreset(p)}
                    aria-pressed={presetId === p.id}
                    style={presetId === p.id ? presetActive : presetBtn}
                  >
                    {p.label}
                  </button>
                ))}
              </div>
            </div>

            <div style={{ display: 'grid', gridTemplateColumns: isPhone ? '1fr' : '1fr 1fr', gap: 12 }}>
              <label style={field}>
                <span style={label}>Provider name</span>
                <input
                  value={providerName}
                  onChange={(e) => setProviderName(e.target.value)}
                  placeholder="claude-sonnet"
                  style={input}
                  required
                />
              </label>
              <label style={field}>
                <span style={label}>Model ID (LiteLLM format)</span>
                <input
                  value={litellmModel}
                  onChange={(e) => setLitellmModel(e.target.value)}
                  placeholder="anthropic/claude-sonnet-4-6"
                  style={input}
                  required
                />
              </label>
            </div>

            {preset.needsBaseURL && (
              <label style={field}>
                <span style={label}>Base URL</span>
                <input
                  value={baseURL}
                  onChange={(e) => setBaseURL(e.target.value)}
                  placeholder="https://api.example.com/v1"
                  style={input}
                  required
                />
              </label>
            )}

            <label style={field}>
              <span style={label}>API key (write-only)</span>
              <input
                type="password"
                autoComplete="off"
                value={apiKey}
                onChange={(e) => setApiKey(e.target.value)}
                placeholder={preset.keyPlaceholder}
                style={input}
                required={!preset.needsBaseURL}
              />
            </label>

            <div style={{ display: 'flex', gap: 10, flexWrap: 'wrap', marginTop: 8 }}>
              <DSButton type="submit" variant="primary" disabled={busy}>
                {busy ? 'Saving model…' : 'Save model & continue'}
              </DSButton>
              {selectorsInNs.length > 0 && (
                <DSButton type="button" variant="secondary" disabled={busy} onClick={() => { setError(''); setStep(2) }}>
                  Skip (use existing model)
                </DSButton>
              )}
            </div>
          </form>
        )}

        {step === 2 && (
          <form onSubmit={handleCreateAgent} style={card}>
            <h2 style={heading}>2. Create your first agent</h2>
            <p style={muted}>
              {createdProvider
                ? <>Model <strong>{createdProvider}</strong> is ready. Pick a starter agent or skip straight to MCP.</>
                : <>Pick a starter agent wired to your model selector, or skip straight to MCP.</>}
            </p>

            <div style={field}>
              <span style={label}>Starter template</span>
              <div style={{ display: 'flex', gap: 8, flexWrap: 'wrap' }}>
                {AGENT_PRESETS.map((p) => (
                  <button
                    key={p.id}
                    type="button"
                    onClick={() => pickAgentPreset(p)}
                    aria-pressed={agentPresetId === p.id}
                    style={agentPresetId === p.id ? presetActive : presetBtn}
                  >
                    {p.label}
                  </button>
                ))}
              </div>
            </div>

            <div style={{ display: 'grid', gridTemplateColumns: isPhone ? '1fr' : '1fr 1fr', gap: 12 }}>
              <label style={field}>
                <span style={label}>Agent name</span>
                <input
                  value={agentName}
                  onChange={(e) => setAgentName(e.target.value)}
                  placeholder="assistant"
                  style={input}
                  required
                />
              </label>
              <label style={field}>
                <span style={label}>Model selector</span>
                {selectorsInNs.length > 0 ? (
                  <select value={selectorName} onChange={(e) => setSelectorName(e.target.value)} style={input}>
                    {selectorsInNs.map((s) => <option key={s.name} value={s.name}>{s.name}</option>)}
                  </select>
                ) : (
                  <input value={selectorName} onChange={(e) => setSelectorName(e.target.value)} style={input} required />
                )}
              </label>
            </div>

            <label style={field}>
              <span style={label}>System prompt</span>
              <textarea
                rows={4}
                value={systemPrompt}
                onChange={(e) => setSystemPrompt(e.target.value)}
                style={{ ...input, resize: 'vertical', fontFamily: 'inherit' }}
              />
            </label>

            <div style={{ display: 'flex', gap: 10, flexWrap: 'wrap', marginTop: 8 }}>
              <DSButton type="submit" variant="primary" disabled={busy}>
                {busy ? 'Creating agent…' : 'Create agent & continue'}
              </DSButton>
              <DSButton type="button" variant="secondary" disabled={busy} onClick={() => { setError(''); setStep(3) }}>
                Skip to MCP setup
              </DSButton>
            </div>
          </form>
        )}

        {step === 3 && (
          <div style={card}>
            <h2 style={heading}>3. Ready to go</h2>
            <p style={muted}>
              {createdAgent
                ? <>Agent <strong>{createdAgent}</strong> is created in <code>{ns}</code>. You can test it right now or connect an MCP client so your AI coding agent can manage resources for you.</>
                : <>Your workspace <code>{ns}</code> is ready. Connect an MCP client so your AI coding agent can build and run agents for you.</>}
            </p>

            {createdAgent && ns && (
              <div style={{ display: 'flex', gap: 10, flexWrap: 'wrap', marginBottom: 16 }}>
                <Link to={agentDetailsPath(ns, createdAgent)} style={primaryLinkBtn}>Run {createdAgent}</Link>
                <Link to={buildPath(ns, createdAgent)} style={linkBtn}>Edit in Builder</Link>
              </div>
            )}

            <div style={field}>
              <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center' }}>
                <span style={label}>MCP client configuration</span>
                <DSButton type="button" variant="secondary" onClick={copySnippet}>
                  {copied ? 'Copied' : 'Copy JSON'}
                </DSButton>
              </div>
              <pre style={codeBlock}>{mcpSnippet}</pre>
            </div>

            <p style={muted}>
              Add more API keys anytime in <Link to={ROUTES.secrets} style={{ color: ds.accent }}>Settings &rarr; Secrets</Link>, or give your AI agent the{' '}
              <a href="https://github.com/heddles/agent-orca/tree/main/skills/agent-orca" target="_blank" rel="noreferrer" style={{ color: ds.accent }}>
                agent-orca skill
              </a>{' '}
              for full MCP tool and CRD manifest guidance.
            </p>
          </div>
        )}
      </div>
    </Page>
  )
}

const card: CSSProperties = {
  display: 'flex', flexDirection: 'column', gap: 14, padding: 20,
  background: ds.surface, border: '1px solid var(--ds-border)', borderRadius: DESIGN.radii.xl,
  boxShadow: 'var(--ds-card-shadow)',
}
const heading: CSSProperties = { margin: 0, fontSize: 17, fontWeight: 600, color: ds.textPrimary }
const muted: CSSProperties = { margin: 0, fontSize: 13, color: ds.textSecondary, lineHeight: 1.5 }
const field: CSSProperties = { display: 'flex', flexDirection: 'column', gap: 6 }
const label: CSSProperties = { fontSize: 12, fontWeight: 600, color: ds.textPrimary }
const input: CSSProperties = {
  padding: '8px 10px', fontSize: 13, borderRadius: DESIGN.radii.md,
  border: '1px solid var(--ds-border)', background: ds.bg, color: ds.textPrimary,
}
const presetBtn: CSSProperties = {
  padding: '6px 12px', fontSize: 12, borderRadius: DESIGN.radii.md, cursor: 'pointer',
  border: '1px solid var(--ds-border)', background: ds.bg, color: ds.textPrimary,
}
const presetActive: CSSProperties = {
  ...presetBtn, borderColor: ds.accent, background: ds.accent, color: '#fff',
}
const errorBox: CSSProperties = {
  padding: '10px 12px', marginBottom: 14, borderRadius: DESIGN.radii.md,
  border: `1px solid ${ds.error}`, color: ds.error, fontSize: 13,
}
const codeBlock: CSSProperties = {
  margin: 0, padding: 12, borderRadius: DESIGN.radii.md, overflowX: 'auto',
  background: ds.bg, border: '1px solid var(--ds-border)', fontSize: 12, color: ds.textPrimary,
}
const linkBtn: CSSProperties = {
  display: 'inline-block', padding: '6px 14px', fontSize: 12, borderRadius: DESIGN.radii.md,
  textDecoration: 'none', border: '1px solid var(--ds-border)', color: ds.textPrimary, background: ds.surface,
}
const primaryLinkBtn: CSSProperties = {
  ...linkBtn, background: ds.accent, color: '#fff', border: `1px solid ${ds.accent}`,
}
