import catalogJson from '../../generated/model-catalog.json';
import type { LLMProvider, ThinkingLevel } from '../../types';
import { MODEL_SUGGESTIONS } from './llmModelSuggestions';

/**
 * pi's model catalog, generated from the worker's installed pi
 * (`npm run gen:catalog` in agent-worker). The worker, API and web images are
 * built from the same commit, so this is the catalog the worker runs with.
 */
export interface CatalogModel {
  id: string;
  name: string;
  reasoning: boolean;
  input: string[];
  context_window: number;
  max_tokens: number;
  cost_input: number;
  cost_output: number;
  thinking_levels: string[];
}

interface ModelCatalog {
  pi_version: string;
  providers: Record<string, CatalogModel[]>;
  retired: string[];
}

const catalog = catalogJson as ModelCatalog;

export const PI_VERSION = catalog.pi_version;

export function catalogModels(provider: LLMProvider): CatalogModel[] {
  return catalog.providers[provider] ?? [];
}

export function catalogModel(provider: LLMProvider, id: string): CatalogModel | undefined {
  return catalogModels(provider).find((m) => m.id === id);
}

/** True for ids that left pi's catalog but keep a full spec in the worker. */
export function isRetiredModel(provider: LLMProvider, id: string): boolean {
  return catalog.retired.includes(`${provider}/${id}`);
}

/**
 * Compare ids so newer versions come first: digit runs compare as numbers
 * ("gpt-6.2" before "gpt-6.1", "claude-opus-5-5" before "claude-opus-4-8").
 */
export function compareIdsNewestFirst(a: string, b: string): number {
  return b.localeCompare(a, 'en', { numeric: true, sensitivity: 'base' });
}

/** Catalog models that are not in the curated suggestions, newest first. */
export function otherCatalogModels(provider: LLMProvider): CatalogModel[] {
  const curated = new Set((MODEL_SUGGESTIONS[provider] ?? []).map((s) => s.value));
  return catalogModels(provider)
    .filter((m) => !curated.has(m.id))
    .sort((a, b) => compareIdsNewestFirst(a.id, b.id));
}

/** One-line description for an option: context and price per million tokens. */
export function describeModel(m: CatalogModel): string {
  const ctx = m.context_window >= 1_000_000
    ? `${+(m.context_window / 1_000_000).toFixed(1)}M`
    : `${Math.round(m.context_window / 1000)}k`;
  const price = m.cost_input || m.cost_output ? ` · $${m.cost_input}/$${m.cost_output}` : '';
  return `${ctx}${price}`;
}

/**
 * Thinking levels the model accepts, or undefined when the model is not in
 * the catalog (custom provider, manual id): then every level is offered.
 */
export function supportedThinkingLevels(provider: LLMProvider, id: string): ThinkingLevel[] | undefined {
  const m = catalogModel(provider, id);
  return m ? (m.thinking_levels as ThinkingLevel[]) : undefined;
}
