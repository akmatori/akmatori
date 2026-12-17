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
  /** Left pi's catalog; the worker keeps their spec for saved configs. */
  retired: Record<string, CatalogModel[]>;
}

const catalog = catalogJson as ModelCatalog;

export const PI_VERSION = catalog.pi_version;

/** Thinking levels from lowest to highest. */
export const THINKING_ORDER: ThinkingLevel[] = ['off', 'minimal', 'low', 'medium', 'high', 'xhigh', 'max'];

export function catalogModels(provider: LLMProvider): CatalogModel[] {
  return catalog.providers[provider] ?? [];
}

/** A model of pi's current catalog (what the picker offers). */
export function catalogModel(provider: LLMProvider, id: string): CatalogModel | undefined {
  return catalogModels(provider).find((m) => m.id === id);
}

/** A model of the current catalog or a retired one the worker still knows. */
export function knownModel(provider: LLMProvider, id: string): CatalogModel | undefined {
  return catalogModel(provider, id) ?? (catalog.retired[provider] ?? []).find((m) => m.id === id);
}

/** True for ids that left pi's catalog but keep a full spec in the worker. */
export function isRetiredModel(provider: LLMProvider, id: string): boolean {
  return !catalogModel(provider, id) && !!knownModel(provider, id);
}

/**
 * Compare ids so newer versions come first: digit runs compare as numbers
 * ("gpt-6.2" before "gpt-6.1", "claude-opus-5-5" before "claude-opus-4-8").
 */
export function compareIdsNewestFirst(a: string, b: string): number {
  return b.localeCompare(a, 'en', { numeric: true, sensitivity: 'base' });
}

const otherModelsCache = new Map<LLMProvider, CatalogModel[]>();

/** Catalog models that are not in the curated suggestions, newest first. Cached. */
export function otherCatalogModels(provider: LLMProvider): CatalogModel[] {
  let models = otherModelsCache.get(provider);
  if (!models) {
    const curated = new Set((MODEL_SUGGESTIONS[provider] ?? []).map((s) => s.value));
    models = catalogModels(provider)
      .filter((m) => !curated.has(m.id))
      .sort((a, b) => compareIdsNewestFirst(a.id, b.id));
    otherModelsCache.set(provider, models);
  }
  return models;
}

/** Case-insensitive substring match on id and display name; blank = all. */
export function filterModels(models: CatalogModel[], query: string): CatalogModel[] {
  const q = query.trim().toLowerCase();
  if (!q) return models;
  return models.filter((m) => m.id.toLowerCase().includes(q) || m.name.toLowerCase().includes(q));
}

/**
 * One-line description for an option: context and catalog price per million
 * tokens. Codex runs on the ChatGPT subscription: no per-token price.
 */
export function describeModel(m: CatalogModel, provider: LLMProvider): string {
  const ctx = m.context_window >= 1_000_000
    ? `${+(m.context_window / 1_000_000).toFixed(1)}M`
    : `${Math.round(m.context_window / 1000)}k`;
  if (provider === 'openai-codex') return `${ctx} · subscription`;
  const price = m.cost_input || m.cost_output ? ` · $${m.cost_input}/$${m.cost_output}` : '';
  return `${ctx}${price}`;
}

/**
 * Thinking levels the model accepts, or undefined when the worker does not
 * know the model (custom provider, manual id): then every level is offered.
 */
export function supportedThinkingLevels(provider: LLMProvider, id: string): ThinkingLevel[] | undefined {
  const m = knownModel(provider, id);
  return m ? (m.thinking_levels as ThinkingLevel[]) : undefined;
}

/**
 * The supported level nearest to `level` (a tie goes to the lower one), or
 * `level` itself when it is supported or the model is unknown.
 */
export function clampThinkingLevel(level: ThinkingLevel, supported: ThinkingLevel[] | undefined): ThinkingLevel {
  if (!supported || supported.length === 0 || supported.includes(level)) return level;
  const at = THINKING_ORDER.indexOf(level);
  let best = supported[0];
  for (const s of supported) {
    const d = Math.abs(THINKING_ORDER.indexOf(s) - at);
    const bestD = Math.abs(THINKING_ORDER.indexOf(best) - at);
    if (d < bestD || (d === bestD && THINKING_ORDER.indexOf(s) < THINKING_ORDER.indexOf(best))) best = s;
  }
  return best;
}

/** The curated Recommended id for a provider, else its first suggestion, else ''. */
export function recommendedModel(provider: LLMProvider): string {
  const suggestions = MODEL_SUGGESTIONS[provider] ?? [];
  const recommended = suggestions.find((s) => s.label.includes('(Recommended)'));
  return recommended?.value ?? suggestions[0]?.value ?? '';
}

/** True when the id is one of the picker's options (curated or catalog). */
export function isListedModel(provider: LLMProvider, id: string): boolean {
  return !!id && ((MODEL_SUGGESTIONS[provider] ?? []).some((s) => s.value === id) || !!catalogModel(provider, id));
}
