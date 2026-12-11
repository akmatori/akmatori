import { describe, it, expect } from 'vitest';
import type { LLMProvider } from '../../types';
import { MODEL_SUGGESTIONS } from './llmModelSuggestions';
import {
  catalogModel,
  compareIdsNewestFirst,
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
    expect(describeModel(m!)).toMatch(/^\d+(\.\d)?[kM]( · \$[\d.]+\/\$[\d.]+)?$/);
  });
});
