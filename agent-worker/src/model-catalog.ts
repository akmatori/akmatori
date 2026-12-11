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
  /** `provider/id` of models that left pi's catalog but keep a full spec in the worker. */
  retired: string[];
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
  return {
    pi_version: piVersion(),
    providers,
    retired: Object.keys(RETIRED_CATALOG_MODELS).sort(),
  };
}

/**
 * Text written to the committed JSON files: one model per line, so a pi bump
 * shows one diff line per changed model. Stable, one trailing newline.
 */
export function renderModelCatalog(catalog: ModelCatalog): string {
  const providers = Object.entries(catalog.providers)
    .map(([p, models]) => {
      const lines = models.map((m) => `      ${JSON.stringify(m)}`).join(",\n");
      return `    ${JSON.stringify(p)}: [${models.length ? `\n${lines}\n    ` : ""}]`;
    })
    .join(",\n");
  return [
    "{",
    `  "pi_version": ${JSON.stringify(catalog.pi_version)},`,
    `  "providers": {\n${providers}\n  },`,
    `  "retired": ${JSON.stringify(catalog.retired)}`,
    "}",
    "",
  ].join("\n");
}
