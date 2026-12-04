import { readFileSync } from "node:fs";
import { resolve } from "node:path";
import { describe, expect, it } from "vitest";
import { getBuiltinModels } from "@earendil-works/pi-ai/providers/all";

// The API (Go) and the web picker each keep their own copy of the Codex
// model ids: the API rejects any other id with 400, and the picker shows
// only these. Both copies must match pi's real `openai-codex` catalog, or a
// pi upgrade silently hides new models (pi 1.7.0 added three).
const REPO = resolve(__dirname, "../..");

function quotedIds(source: string, start: RegExp, end: string, id: RegExp): string[] {
  const from = source.search(start);
  expect(from, `start marker ${start} not found`).toBeGreaterThanOrEqual(0);
  const to = source.indexOf(end, from);
  expect(to, `end marker ${end} not found`).toBeGreaterThan(from);
  // Drop comments first: a commented-out id is not offered, so it must not count.
  const code = source
    .slice(from, to)
    .replace(/\/\*[\s\S]*?\*\//g, "")
    .replace(/\/\/[^\n]*/g, "");
  return [...code.matchAll(id)].map((m) => m[1]);
}

// No de-duplication: a repeated id is a bug (two picker rows, same React key).
const sorted = (ids: string[]) => [...ids].sort();

describe("Codex model catalog", () => {
  const catalog = sorted(getBuiltinModels("openai-codex" as any).map((model) => model.id));

  it("pi still ships a Codex catalog", () => {
    expect(catalog.length).toBeGreaterThan(0);
  });

  it("the Go allow-list matches pi's catalog", () => {
    const go = readFileSync(resolve(REPO, "internal/database/models_settings.go"), "utf8");
    expect(sorted(quotedIds(go, /var codexModels = \[\]string\{/, "}", /"([^"]+)"/g))).toEqual(catalog);
  });

  it("the Go default model is in pi's catalog", () => {
    const go = readFileSync(resolve(REPO, "internal/database/models_settings.go"), "utf8");
    const match = go.match(/CodexDefaultModel\s*=\s*"([^"]+)"/);
    expect(match).not.toBeNull();
    expect(catalog).toContain(match![1]);
  });

  it("the web picker matches pi's catalog", () => {
    const web = readFileSync(resolve(REPO, "web/src/components/settings/llmModelSuggestions.ts"), "utf8");
    expect(sorted(quotedIds(web, /'openai-codex':\s*\[/, "],", /value:\s*'([^']+)'/g))).toEqual(catalog);
  });
});
