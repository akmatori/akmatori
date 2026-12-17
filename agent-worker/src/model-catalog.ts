/**
 * The model catalog of the installed pi, in the shape the API and the web UI
 * read. `tests/model-catalog.test.ts` compares it with the two committed
 * copies (`web/src/generated/model-catalog.json`,
 * `internal/database/model_catalog.json`); `npm run gen:catalog` rewrites
 * them after a pi bump.
 */
import { getSupportedThinkingLevels } from "@earendil-works/pi-ai";
import { getBuiltinModels } from "@earendil-works/pi-ai/providers/all";
import type { Model } from "@earendil-works/pi-ai";
import { existsSync, readFileSync } from "node:fs";
import { fileURLToPath } from "node:url";
import { dirname, join } from "node:path";
import { RETIRED_CATALOG_MODELS } from "./retired-models.js";

/** Akmatori providers that have a pi catalog (`custom` has none). */
export const CATALOG_PROVIDERS = [
  "openai",
  "openai-codex",
  "anthropic",
  "google",
  "openrouter",
  "nvidia",
  "minimax",
  "ant-ling",
] as const;

export interface CatalogModel {
  id: string;
  name: string;
  reasoning: boolean;
  /** "text", "image" */
  input: string[];
  context_window: number;
  max_tokens: number;
  /** USD per million tokens; 0 = unknown or free. */
  cost_input: number;
  cost_output: number;
  /** Thinking levels the model accepts (pi's `getSupportedThinkingLevels`). */
  thinking_levels: string[];
}

export interface ModelCatalog {
  pi_version: string;
  providers: Record<string, CatalogModel[]>;
  /** Models that left pi's catalog but keep a full spec in the worker, per provider. */
  retired: Record<string, CatalogModel[]>;
}

function toCatalogModel(m: Model<any>): CatalogModel {
  return {
    id: m.id,
    name: m.name,
    reasoning: !!m.reasoning,
    input: [...(m.input ?? ["text"])],
    context_window: m.contextWindow,
    max_tokens: m.maxTokens,
    cost_input: m.cost?.input ?? 0,
    cost_output: m.cost?.output ?? 0,
    thinking_levels: [...getSupportedThinkingLevels(m)],
  };
}

function piVersion(): string {
  // pi-ai's `exports` hide package.json and are import-only: find the
  // installed package by walking up node_modules from this file.
  let dir = dirname(fileURLToPath(import.meta.url));
  for (;;) {
    const pkg = join(dir, "node_modules", "@earendil-works", "pi-ai", "package.json");
    if (existsSync(pkg)) return (JSON.parse(readFileSync(pkg, "utf8")) as { version: string }).version;
    const up = dirname(dir);
    if (up === dir) throw new Error("model-catalog: @earendil-works/pi-ai is not installed");
    dir = up;
  }
}

export function buildModelCatalog(): ModelCatalog {
  const byId = (a: { id: string }, b: { id: string }) => (a.id < b.id ? -1 : a.id > b.id ? 1 : 0);
  const providers: Record<string, CatalogModel[]> = {};
  for (const p of CATALOG_PROVIDERS) {
    providers[p] = (getBuiltinModels(p as any) ?? []).map(toCatalogModel).sort(byId);
  }
  // A retired id resolves to a synthesized spec with the retained fields on
  // top (as `resolveModel()` builds it), so its limits and thinking levels
  // are the ones the worker uses.
  const retired: Record<string, CatalogModel[]> = {};
  for (const key of Object.keys(RETIRED_CATALOG_MODELS)) {
    const slash = key.indexOf("/");
    const provider = key.slice(0, slash);
    const id = key.slice(slash + 1);
    const spec = {
      id,
      name: id,
      reasoning: true,
      input: ["text"],
      cost: { input: 0, output: 0, cacheRead: 0, cacheWrite: 0 },
      contextWindow: 128_000,
      maxTokens: 16_384,
      ...RETIRED_CATALOG_MODELS[key],
    } as Model<any>;
    (retired[provider] ??= []).push(toCatalogModel(spec));
  }
  for (const models of Object.values(retired)) models.sort(byId);
  const retiredSorted: Record<string, CatalogModel[]> = {};
  for (const p of Object.keys(retired).sort()) retiredSorted[p] = retired[p];
  return {
    pi_version: piVersion(),
    providers,
    retired: retiredSorted,
  };
}

/**
 * Text written to the committed JSON files: one model per line, so a pi bump
 * shows one diff line per changed model. Stable, one trailing newline.
 */
export function renderModelCatalog(catalog: ModelCatalog): string {
  const group = (byProvider: Record<string, CatalogModel[]>) =>
    Object.entries(byProvider)
      .map(([p, models]) => {
        const lines = models.map((m) => `      ${JSON.stringify(m)}`).join(",\n");
        return `    ${JSON.stringify(p)}: [${models.length ? `\n${lines}\n    ` : ""}]`;
      })
      .join(",\n");
  return [
    "{",
    `  "pi_version": ${JSON.stringify(catalog.pi_version)},`,
    `  "providers": {\n${group(catalog.providers)}\n  },`,
    `  "retired": {\n${group(catalog.retired)}\n  }`,
    "}",
    "",
  ].join("\n");
}
