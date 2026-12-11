import { describe, it, expect, vi, beforeEach } from 'vitest';
import { render, screen, fireEvent, waitFor } from '@testing-library/react';
import type { LLMConfig } from '../../types';

const llmSettingsApi = vi.hoisted(() => ({
  list: vi.fn(),
  get: vi.fn(),
  create: vi.fn(),
  update: vi.fn(),
  delete: vi.fn(),
  activate: vi.fn(),
  setFallback: vi.fn(),
}));

vi.mock('../../api/client', () => ({ llmSettingsApi }));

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
