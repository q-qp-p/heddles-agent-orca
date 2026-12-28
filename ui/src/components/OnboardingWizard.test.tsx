import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import { MemoryRouter } from 'react-router'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { OnboardingWizard } from './OnboardingWizard'

const putSecretMock = vi.fn()
const createResourceMock = vi.fn()
const getBuilderOptionsMock = vi.fn()
const getMeMock = vi.fn()

vi.mock('../api/secrets', () => ({
  putSecret: (...args: unknown[]) => putSecretMock(...args),
}))

vi.mock('../api/builder', () => ({
  createResource: (...args: unknown[]) => createResourceMock(...args),
  getBuilderOptions: () => getBuilderOptionsMock(),
}))

vi.mock('../api/fleet', () => ({
  getMe: () => getMeMock(),
}))

vi.mock('../lib/namespace', () => ({
  useNamespace: () => ({ namespace: 'team-a', setNamespace: vi.fn() }),
}))

describe('OnboardingWizard', () => {
  beforeEach(() => {
    putSecretMock.mockReset()
    createResourceMock.mockReset()
    getBuilderOptionsMock.mockReset()
    getMeMock.mockReset()

    getMeMock.mockResolvedValue({ workspaces: [{ namespace: 'team-a' }] })
    getBuilderOptionsMock.mockResolvedValue({
      modelSelectors: [],
      tools: [],
      mcpServers: [],
      knowledgeBases: [],
      guardrailPolicies: [],
      draft: { available: false },
    })
    putSecretMock.mockResolvedValue({ name: 'claude-sonnet-api-key', namespace: 'team-a', keys: ['api-key'] })
    createResourceMock.mockResolvedValue({ metadata: { name: 'ok', namespace: 'team-a' } })
  })

  it('creates Secret, ModelProvider, default ModelSelector, then starter Agent', async () => {
    render(
      <MemoryRouter>
        <OnboardingWizard />
      </MemoryRouter>,
    )

    const keyInput = screen.getByLabelText(/API key/i) as HTMLInputElement
    fireEvent.change(keyInput, { target: { value: 'sk-ant-test-key' } })
    fireEvent.click(screen.getByRole('button', { name: /Save model & continue/i }))

    await waitFor(() => expect(screen.getByText(/2\. Create your first agent/i)).toBeInTheDocument())

    expect(putSecretMock).toHaveBeenCalledWith('team-a', 'claude-sonnet-api-key', { 'api-key': 'sk-ant-test-key' })
    expect(createResourceMock).toHaveBeenCalledWith('modelproviders', expect.objectContaining({
      apiVersion: 'agentorca.agentorca.io/v1alpha1',
      kind: 'ModelProvider',
      metadata: { name: 'claude-sonnet', namespace: 'team-a' },
      spec: expect.objectContaining({
        litellmModel: 'anthropic/claude-sonnet-4-6',
        credentialsRef: { name: 'claude-sonnet-api-key', key: 'api-key' },
      }),
    }))
    expect(createResourceMock).toHaveBeenCalledWith('modelselectors', expect.objectContaining({
      kind: 'ModelSelector',
      metadata: { name: 'default', namespace: 'team-a' },
    }))

    // Step 2: create starter agent
    fireEvent.click(screen.getByRole('button', { name: /Create agent & continue/i }))
    await waitFor(() => expect(screen.getByText(/3\. Ready to go/i)).toBeInTheDocument())

    expect(createResourceMock).toHaveBeenCalledWith('agents', expect.objectContaining({
      kind: 'Agent',
      metadata: { name: 'assistant', namespace: 'team-a' },
      spec: expect.objectContaining({
        modelSelectorRef: 'default',
      }),
    }))
    expect(screen.getByRole('link', { name: /Run assistant/i })).toBeInTheDocument()
  })

  it('allows skipping model setup when a ModelSelector already exists', async () => {
    getBuilderOptionsMock.mockResolvedValue({
      modelSelectors: [{ name: 'existing-router', namespace: 'team-a' }],
      tools: [],
      mcpServers: [],
      knowledgeBases: [],
      guardrailPolicies: [],
      draft: { available: false },
    })

    render(
      <MemoryRouter>
        <OnboardingWizard />
      </MemoryRouter>,
    )

    const skipBtn = await screen.findByRole('button', { name: /Skip \(use existing model\)/i })
    fireEvent.click(skipBtn)
    expect(screen.getByText(/2\. Create your first agent/i)).toBeInTheDocument()

    fireEvent.click(screen.getByRole('button', { name: /Skip to MCP setup/i }))
    expect(screen.getByText(/3\. Ready to go/i)).toBeInTheDocument()
    expect(putSecretMock).not.toHaveBeenCalled()
    expect(createResourceMock).not.toHaveBeenCalled()
  })
})
