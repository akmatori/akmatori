import { describe, it, expect, vi, beforeEach } from 'vitest';
import { render, screen, fireEvent, waitFor } from '@testing-library/react';
import type { LLMConfig, LLMTestResult } from '../../types';

const llmSettingsApi = vi.hoisted(() => ({
  list: vi.fn(),
  get: vi.fn(),
  create: vi.fn(),
  update: vi.fn(),
  delete: vi.fn(),
  activate: vi.fn(),
  setFallback: vi.fn(),
  test: vi.fn(),
}));

vi.mock('../../api/client', () => ({
  llmSettingsApi,
  codexAuthApi: { status: async () => ({ connected: false, pending: false }) },
}));

import LLMSettingsSection from './LLMSettingsSection';

const savedConfig = (over: Partial<LLMConfig> = {}): LLMConfig =>
  ({
    id: 3,
    name: 'Old OpenAI',
    provider: 'openai',
    model: 'o4-mini',
    thinking_level: 'high',
    base_url: '',
    api_key: 'sk-…abcd',
    is_configured: true,
    model_in_catalog: true,
    enabled: true,
    active: false,
    fallback: false,
    temperature: null,
    top_p: null,
    top_k: null,
    max_tokens: null,
    created_at: '',
    updated_at: '',
    ...over,
  }) as LLMConfig;

const modelSelect = () => {
  const select = Array.from(document.querySelectorAll('select')).find((s) =>
    Array.from(s.options).some((o) => o.text === 'Other (enter manually)'),
  );
  if (!select) throw new Error('model select not found');
  return select;
};

const optionValues = (select: HTMLSelectElement) => Array.from(select.options).map((o) => o.value);

beforeEach(() => {
  vi.clearAllMocks();
  llmSettingsApi.list.mockResolvedValue({ configs: [], active_id: 0 });
  llmSettingsApi.create.mockResolvedValue(savedConfig());
});

async function openCreate(provider: string) {
  render(<LLMSettingsSection />);
  fireEvent.click(await screen.findByText('Add Configuration'));
  fireEvent.click(screen.getByText(provider));
}

describe('LLM config form: model picker', () => {
  it('keeps manual entry open while the text matches a catalog id on the way', async () => {
    await openCreate('OpenAI');
    fireEvent.change(modelSelect(), { target: { value: '__custom__' } });
    const input = screen.getByPlaceholderText('Enter model name');
    // "gpt-4.1" is a catalog id: before the fix the input closed here.
    fireEvent.change(input, { target: { value: 'gpt-4.1' } });
    expect(screen.getByPlaceholderText('Enter model name')).toBeTruthy();
    fireEvent.change(screen.getByPlaceholderText('Enter model name'), { target: { value: 'gpt-4.1-private' } });
    expect((screen.getByPlaceholderText('Enter model name') as HTMLInputElement).value).toBe('gpt-4.1-private');
  });

  it('moves the thinking level to one the chosen model accepts', async () => {
    await openCreate('OpenAI');
    // gpt-4.1 is not a reasoning model: pi accepts only "off".
    fireEvent.change(modelSelect(), { target: { value: 'gpt-4.1' } });
    fireEvent.change(screen.getByPlaceholderText(/Production/), { target: { value: 'Plain' } });
    fireEvent.change(document.querySelector('input[type="password"]')!, { target: { value: 'sk-1' } });
    fireEvent.click(screen.getByText('Create'));
    await waitFor(() => expect(llmSettingsApi.create).toHaveBeenCalledTimes(1));
    expect(llmSettingsApi.create.mock.calls[0][0]).toMatchObject({ model: 'gpt-4.1', thinking_level: 'off' });
  });

  it('filters the long OpenRouter list and keeps the selected model', async () => {
    await openCreate('OpenRouter');
    const before = modelSelect().options.length;
    fireEvent.change(screen.getByLabelText('Filter models'), { target: { value: 'gemma' } });
    const values = optionValues(modelSelect());
    expect(values.length).toBeLessThan(before);
    expect(values.some((v) => v.includes('gemma'))).toBe(true);
    // The Recommended model stays selectable while the filter hides others.
    expect(values).toContain(modelSelect().value);
  });

  it('offers a retired model only its known thinking levels, plus the saved one', async () => {
    llmSettingsApi.list.mockResolvedValue({ configs: [savedConfig({ thinking_level: 'max' })], active_id: 0 });
    render(<LLMSettingsSection />);
    fireEvent.click((await screen.findAllByTitle('Edit'))[0]);
    if (!document.querySelector('select option[value="xhigh"], select option[value="low"]')) {
      fireEvent.click(screen.getByText('Advanced settings'));
    }
    const thinking = Array.from(document.querySelectorAll('select')).find((s) =>
      Array.from(s.options).some((o) => o.value === 'medium'),
    )!;
    // o4-mini (retired spec): low, medium, high; the saved "max" stays visible.
    expect(optionValues(thinking)).toEqual(['low', 'medium', 'high', 'max']);
    expect(thinking.value).toBe('max');
  });
});

describe('LLM config form: Test button', () => {
  const testButton = () => screen.getByRole('button', { name: /^Test/ }) as HTMLButtonElement;
  const keyInput = () => document.querySelector('input[type="password"]')!;

  it('shows that typed, unsaved settings work, and saves nothing', async () => {
    let answer!: (result: LLMTestResult) => void;
    llmSettingsApi.test.mockReturnValue(new Promise((resolve) => { answer = resolve; }));
    await openCreate('OpenAI');
    expect(testButton().disabled).toBe(true); // no key yet
    fireEvent.change(keyInput(), { target: { value: 'sk-typed' } });
    expect(llmSettingsApi.test).not.toHaveBeenCalled(); // only on a click

    fireEvent.click(testButton());
    expect(testButton().textContent).toBe('Testing...');
    expect(testButton().disabled).toBe(true);
    answer({ ok: true, message: 'The model answered.' });

    expect((await screen.findByRole('status')).textContent).toContain('The model answered.');
    expect(testButton().disabled).toBe(false);
    expect(llmSettingsApi.test).toHaveBeenCalledTimes(1);
    expect(llmSettingsApi.test.mock.calls[0][0]).toMatchObject({ provider: 'openai', api_key: 'sk-typed', thinking_level: 'medium' });
    expect(llmSettingsApi.test.mock.calls[0][0].id).toBeUndefined();
    expect(llmSettingsApi.create).not.toHaveBeenCalled();
  });

  it('shows the reason of a failed test until a value changes', async () => {
    llmSettingsApi.test.mockResolvedValue({ ok: false, reason: 'invalid_key', message: 'The provider rejected the API key.' });
    await openCreate('OpenAI');
    fireEvent.change(keyInput(), { target: { value: 'sk-wrong' } });
    fireEvent.click(testButton());
    expect((await screen.findByRole('status')).textContent).toContain('The provider rejected the API key.');

    fireEvent.change(keyInput(), { target: { value: 'sk-other' } });
    expect(screen.queryByRole('status')).toBeNull();
  });

  it('tests a saved configuration with its saved key, and shows an error of the call', async () => {
    llmSettingsApi.list.mockResolvedValue({ configs: [savedConfig()], active_id: 0 });
    llmSettingsApi.test.mockRejectedValue(new Error('Enter the API key again to test'));
    render(<LLMSettingsSection />);
    fireEvent.click((await screen.findAllByTitle('Edit'))[0]);
    fireEvent.click(testButton());
    expect((await screen.findByRole('status')).textContent).toContain('Enter the API key again to test');
    expect(llmSettingsApi.test.mock.calls[0][0]).toMatchObject({ id: 3, model: 'o4-mini', thinking_level: 'high', temperature: null });
    expect(llmSettingsApi.test.mock.calls[0][0].api_key).toBeUndefined();
  });

  it('saves without a test', async () => {
    llmSettingsApi.list.mockResolvedValue({ configs: [savedConfig()], active_id: 0 });
    llmSettingsApi.update.mockResolvedValue(savedConfig());
    render(<LLMSettingsSection />);
    fireEvent.click((await screen.findAllByTitle('Edit'))[0]);
    fireEvent.click(screen.getByText('Save'));
    await waitFor(() => expect(llmSettingsApi.update).toHaveBeenCalledTimes(1));
    expect(llmSettingsApi.test).not.toHaveBeenCalled();
  });

  it('explains why a Codex subscription has no Test button', async () => {
    await openCreate('Codex Subscription');
    expect(screen.queryByRole('button', { name: /^Test/ })).toBeNull();
    expect(screen.getByText(/No test for a Codex subscription/)).toBeTruthy();
  });
});
