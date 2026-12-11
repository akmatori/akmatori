import { describe, it, expect } from 'vitest';
import type { LLMProvider } from '../../types';
import { MODEL_SUGGESTIONS } from './llmModelSuggestions';
import {
  catalogModel,
  catalogModels,
  clampThinkingLevel,
  compareIdsNewestFirst,
  filterModels,
  recommendedModel,
  describeModel,
  isRetiredModel,
  otherCatalogModels,
  supportedThinkingLevels,
} from './modelCatalog';

describe('model catalog', () => {
  // A pi bump that drops a curated id fails here after `npm run gen:catalog`.
  it('has every curated suggestion', () => {
    const missing: string[] = [];
    for (const [provider, entries] of Object.entries(MODEL_SUGGESTIONS)) {
      for (const { value } of entries) {
        if (!catalogModel(provider as LLMProvider, value)) missing.push(`${provider}/${value}`);
      }
    }
    expect(missing).toEqual([]);
  });

  it('lists the rest of the catalog without the curated ids, newest first', () => {
    const others = otherCatalogModels('openai-codex').map((m) => m.id);
    const curated = MODEL_SUGGESTIONS['openai-codex'].map((s) => s.value);
    expect(others.some((id) => curated.includes(id))).toBe(false);
    // pi 1.9.1 Codex ids that the curated list does not carry.
    expect(others).toEqual(expect.arrayContaining(['gpt-6.2-sol', 'gpt-6.2-astra', 'gpt-6.1-terra']));
    expect(others.indexOf('gpt-6.2-sol')).toBeLessThan(others.indexOf('gpt-6.1-terra'));
  });

  it('orders versions numerically', () => {
    const ids = ['gpt-6.1-sol', 'gpt-6.10-sol', 'gpt-6.2-sol'].sort(compareIdsNewestFirst);
    expect(ids).toEqual(['gpt-6.10-sol', 'gpt-6.2-sol', 'gpt-6.1-sol']);
  });

  it('offers only the thinking levels the model accepts', () => {
    expect(supportedThinkingLevels('openai-codex', 'gpt-6.2-sol')).not.toContain('off');
    expect(supportedThinkingLevels('openai-codex', 'gpt-5.6-terra')).toContain('off');
    expect(supportedThinkingLevels('custom', 'anything')).toBeUndefined();
  });

  it('knows retired ids and describes models', () => {
    expect(isRetiredModel('openai', 'o4-mini')).toBe(true);
    expect(isRetiredModel('openai', 'gpt-5.5')).toBe(false);
    const m = catalogModel('anthropic', 'claude-sonnet-5');
    expect(m).toBeDefined();
    expect(describeModel(m!, 'anthropic')).toMatch(/^\d+(\.\d)?[kM]( · \$[\d.]+\/\$[\d.]+)?$/);
  });
});

describe('model catalog helpers', () => {
  it('clamps a thinking level to the nearest supported one, ties going lower', () => {
    expect(clampThinkingLevel('medium', ['off'])).toBe('off');
    expect(clampThinkingLevel('off', ['minimal', 'low', 'medium'])).toBe('minimal');
    expect(clampThinkingLevel('max', ['low', 'medium', 'high'])).toBe('high');
    expect(clampThinkingLevel('medium', ['low', 'high'])).toBe('low');
    expect(clampThinkingLevel('high', undefined)).toBe('high');
  });

  it('shows Codex as subscription, without a per-token price', () => {
    const m = catalogModel('openai-codex', 'gpt-6.2-astra')!;
    expect(describeModel(m, 'openai-codex')).toMatch(/subscription$/);
    expect(describeModel(m, 'openai-codex')).not.toContain('$');
  });

  it('knows the thinking levels of retired ids', () => {
    expect(supportedThinkingLevels('openai', 'o4-mini')).toEqual(['low', 'medium', 'high']);
  });

  it('filters by id or name and picks the Recommended model', () => {
    const all = catalogModels('openrouter');
    expect(filterModels(all, 'GEMMA').every((m) => /gemma/i.test(m.id) || /gemma/i.test(m.name))).toBe(true);
    expect(filterModels(all, ' ')).toBe(all);
    expect(recommendedModel('openai')).toBe('gpt-5.6-terra');
    expect(recommendedModel('custom')).toBe('');
  });
});
