import { describe, it, expect, vi, beforeEach } from 'vitest';
import { render, screen, fireEvent, waitFor } from '@testing-library/react';
import { MemoryRouter } from 'react-router-dom';
import type { LLMConfig, LLMTestResult } from '../types';

const llmSettingsApi = vi.hoisted(() => ({ list: vi.fn(), update: vi.fn(), test: vi.fn() }));

vi.mock('../api/client', () => ({
  llmSettingsApi,
  // The rest is only for Layout.
  proposalsApi: { pendingCount: () => Promise.resolve({ pending: 0 }) },
  systemApi: { status: () => Promise.resolve({ worker: { connected: true, last_message_age_seconds: 5 } }) },
  subscribeApiAvailability: () => () => {},
}));
vi.mock('../context/useAuth', () => ({ useAuth: () => ({ user: { username: 'tester' }, logout: vi.fn() }) }));
vi.mock('../context/useTheme', () => ({ useTheme: () => ({ theme: 'light', setTheme: vi.fn() }) }));

import Layout from './Layout';
import OnboardingWizard from './OnboardingWizard';

// The configuration of a new installation: active, but without a key.
const openAI = { id: 1, name: 'OpenAI', provider: 'openai', model: 'gpt-5.5', active: true, is_configured: false } as LLMConfig;
const codex = { ...openAI, id: 7, name: 'My Codex', provider: 'openai-codex' } as LLMConfig;

const testButton = () => screen.getByRole('button', { name: /^Test/ }) as HTMLButtonElement;
const typeKey = (value: string) => fireEvent.change(screen.getByPlaceholderText('Enter your API key'), { target: { value } });

function renderWizard(config?: LLMConfig) {
  llmSettingsApi.list.mockResolvedValue({ configs: [config ?? openAI], active_id: (config ?? openAI).id, fallback_id: 0 });
  // New ones each time: the wizard calls onComplete 1.5 s after saving, maybe in the next test.
  const onComplete = vi.fn();
  const onSkip = vi.fn();
  render(<OnboardingWizard config={config} onComplete={onComplete} onSkip={onSkip} />);
  return { onComplete, onSkip };
}

async function continueAndExpectSaved(key: string) {
  fireEvent.click(screen.getByRole('button', { name: 'Get Started' }));
  expect(await screen.findByText("You're all set!")).toBeTruthy();
  expect(llmSettingsApi.update.mock.calls).toEqual([[1, { api_key: key }]]);
}

beforeEach(() => {
  vi.resetAllMocks();
  localStorage.clear();
  llmSettingsApi.update.mockResolvedValue(openAI);
});

describe('OnboardingWizard: Test button', () => {
  it('shows that the typed key works, and saves nothing until the user continues', async () => {
    let answer!: (result: LLMTestResult) => void;
    llmSettingsApi.test.mockReturnValue(new Promise((resolve) => { answer = resolve; }));
    renderWizard(openAI);
    expect(screen.getByText(/The key is for "OpenAI" \(gpt-5\.5\)/)).toBeTruthy();
    expect(testButton().disabled).toBe(true); // no key yet
    typeKey(' sk-typed ');
    expect(llmSettingsApi.test).not.toHaveBeenCalled(); // only on a click

    fireEvent.click(testButton());
    expect(testButton().textContent).toBe('Testing...');
    expect(testButton().disabled).toBe(true);
    answer({ ok: true, message: 'The model answered.' });

    expect((await screen.findByRole('status')).textContent).toContain('The model answered.');
    // The saved model settings with the typed key, trimmed as it is saved.
    expect(llmSettingsApi.test.mock.calls).toEqual([[{ id: 1, api_key: 'sk-typed' }]]);
    expect(llmSettingsApi.update).not.toHaveBeenCalled();

    await continueAndExpectSaved('sk-typed');
  });

  it('shows the reason for a wrong key until the key changes', async () => {
    llmSettingsApi.test.mockResolvedValue({ ok: false, reason: 'invalid_key', message: 'The provider rejected the API key.' });
    renderWizard(openAI);
    typeKey('sk-wrong');
    fireEvent.click(testButton());
    expect((await screen.findByRole('status')).textContent).toContain('The provider rejected the API key.');

    typeKey('sk-other');
    expect(screen.queryByRole('status')).toBeNull();
    expect(testButton().disabled).toBe(false);
  });

  it('continues after a failed test', async () => {
    llmSettingsApi.test.mockRejectedValue(new Error('Connection failed: offline'));
    renderWizard(openAI);
    typeKey('sk-wrong');
    fireEvent.click(testButton());
    expect((await screen.findByRole('status')).textContent).toContain('Connection failed: offline');
    await continueAndExpectSaved('sk-wrong');
  });

  it('continues while a test is still running', async () => {
    llmSettingsApi.test.mockReturnValue(new Promise(() => {}));
    renderWizard(openAI);
    typeKey('sk-slow');
    fireEvent.click(testButton());
    await continueAndExpectSaved('sk-slow');
  });

  it('continues without a test', async () => {
    const { onComplete } = renderWizard(openAI);
    typeKey('sk-untested');
    await continueAndExpectSaved('sk-untested');
    await waitFor(() => expect(onComplete).toHaveBeenCalledTimes(1), { timeout: 3000 });
    expect(llmSettingsApi.test).not.toHaveBeenCalled();
  });

  it('explains why a Codex subscription has no test, and lets the user skip', () => {
    const { onSkip } = renderWizard(codex);
    expect(screen.queryByRole('button', { name: /^Test/ })).toBeNull();
    expect(screen.getByText(/uses a Codex subscription, so there is no API key to enter or test/)).toBeTruthy();
    fireEvent.click(screen.getByText('Skip for now'));
    expect(onSkip).toHaveBeenCalledTimes(1);
  });

  it('has no Test button but still saves when the active configuration is not known', async () => {
    renderWizard();
    expect(screen.queryByRole('button', { name: /^Test/ })).toBeNull();
    typeKey('sk-typed');
    await continueAndExpectSaved('sk-typed');
  });

  it('gets the active configuration from the setup check of the page, without an extra call', async () => {
    vi.stubGlobal('matchMedia', () => ({ matches: false, addEventListener: () => {}, removeEventListener: () => {} }));
    llmSettingsApi.list.mockResolvedValue({ configs: [{ ...openAI, id: 2, name: 'Google' }, openAI], active_id: 1, fallback_id: 0 });
    llmSettingsApi.test.mockResolvedValue({ ok: true, message: 'The model answered.' });
    render(<MemoryRouter><Layout><div>content</div></Layout></MemoryRouter>);

    expect(await screen.findByText(/The key is for "OpenAI"/)).toBeTruthy();
    typeKey('sk-typed');
    fireEvent.click(testButton());
    expect(await screen.findByText('The model answered.')).toBeTruthy();
    expect(llmSettingsApi.test.mock.calls).toEqual([[{ id: 1, api_key: 'sk-typed' }]]);
    // As before: one for the setup check and one for the status in the top bar.
    expect(llmSettingsApi.list).toHaveBeenCalledTimes(2);
    vi.unstubAllGlobals();
  });
});
