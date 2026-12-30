import { describe, it, expect } from "vitest";
import { existsSync, mkdirSync, readFileSync, writeFileSync } from "node:fs";
import { dirname, resolve } from "node:path";
import { fileURLToPath } from "node:url";
import { buildModelCatalog, renderModelCatalog } from "../src/model-catalog.js";

const root = resolve(dirname(fileURLToPath(import.meta.url)), "../..");
const COPIES = [
  resolve(root, "web/src/generated/model-catalog.json"),
  resolve(root, "internal/database/model_catalog.json"),
];

// `npm run gen:catalog` sets this to rewrite the committed copies.
const UPDATE = process.env.UPDATE_MODEL_CATALOG === "1";

describe("model catalog", () => {
  const text = renderModelCatalog(buildModelCatalog());

  it.each(COPIES)("committed copy %s matches the installed pi", (path) => {
    if (UPDATE) {
      mkdirSync(dirname(path), { recursive: true });
      writeFileSync(path, text);
    }
    expect(existsSync(path), `${path} is missing: run \`npm run gen:catalog\``).toBe(true);
    expect(
      readFileSync(path, "utf8") === text,
      `${path} differs from the installed pi catalog: run \`npm run gen:catalog\` in agent-worker and review the diff`,
    ).toBe(true);
  });

  it("covers every catalog provider and lists supported thinking levels", () => {
    const catalog = buildModelCatalog();
    expect(catalog.providers["openai-codex"].length).toBeGreaterThan(0);
    const sol = catalog.providers["openai-codex"].find((m) => m.id === "gpt-6.2-sol");
    expect(sol?.thinking_levels).not.toContain("off");
    const o4 = catalog.retired.openai.find((m) => m.id === "o4-mini");
    expect(o4?.thinking_levels).toEqual(["low", "medium", "high"]);
    expect(o4?.max_tokens).toBe(100_000);
    // Dropped in pi 1.12.0: the picker keeps their pi 1.9.1 effort levels and prices.
    const gpt5pro = catalog.retired.openai.find((m) => m.id === "gpt-5-pro");
    expect(gpt5pro?.thinking_levels).toEqual(["high"]);
    expect(gpt5pro?.cost_input).toBe(15);
    const o3 = catalog.retired.openai.find((m) => m.id === "o3");
    expect(o3?.thinking_levels).toEqual(["low", "medium", "high"]);
    expect(o3?.max_tokens).toBe(100_000);
    // Dropped from OpenRouter / NVIDIA in pi 1.12.0: pi 1.9.1's effort levels and limits.
    const or = (id: string) => catalog.retired.openrouter.find((m) => m.id === id);
    expect(or("openai/gpt-5-pro")?.thinking_levels).toEqual(["high"]);
    expect(or("openai/gpt-5-pro")?.input).toEqual(["text", "image"]);
    expect(or("openai/o3")?.thinking_levels).toEqual(["minimal", "low", "medium", "high"]);
    expect(or("openai/o3-pro")?.max_tokens).toBe(100_000);
    expect(or("meta/muse-ember-1.1:free")?.thinking_levels).toEqual(["minimal", "low", "medium", "high", "xhigh", "max"]);
    expect(or("tencent/hy3")?.thinking_levels).toEqual(["off", "low", "high"]);
    expect(or("thinkingmachines/inkling-small")?.thinking_levels).toEqual(["off", "minimal", "low", "medium", "high", "max"]);
    expect(or("z-ai/glm-4.5")?.thinking_levels).toEqual(["off", "minimal", "low", "medium", "high"]);
    const mistral = catalog.retired.nvidia.find((m) => m.id === "mistralai/mistral-large-4-1t-a52b");
    expect(mistral?.input).toEqual(["text", "image"]);
    expect(mistral?.context_window).toBe(262_144);
    expect(mistral?.max_tokens).toBe(262_144);
  });
});
