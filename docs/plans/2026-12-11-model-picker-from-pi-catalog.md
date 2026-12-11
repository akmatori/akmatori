# Model picker from pi's catalog (#148)

Status (2026-12-11): IN PROGRESS on branch `feat/catalog-picker` (worktree `wt/catalog-picker`).
- Step 1 (generator + JSON + drift test): DONE (`src/model-catalog.ts`, `src/retired-models.ts`, `tests/model-catalog.test.ts`, `npm run gen:catalog`).
- Step 2 (drift test): DONE with step 1. Step 3 (Go): DONE. Step 4 (web): DONE. Step 5 (rules): DONE.
- Supersedes #138 (Codex list + drift test): close it when this PR merges.

## Facts checked on pi 1.9.1

- `getBuiltinModels(p)` from `@earendil-works/pi-ai/providers/all`: openai 41, openai-codex 10,
  anthropic 16, google 24, openrouter 419, nvidia 13, minimax 5, ant-ling 5 models.
- **No built-in model sets `rank` or `label`** (0 of 533). Those fields come only from llama.cpp and
  extension providers. So the order comes from us (curated overlay first, then the rest by id, newest
  version first), not from pi.
- Each model has `thinkingLevelMap`: a level mapped to `null` is not supported (gpt-6.1-sol and
  gpt-6.2-* reject `off`). The picker can offer only the supported levels.
- Fields we use: `id`, `name`, `reasoning`, `input`, `contextWindow`, `maxTokens`, `cost.input`,
  `cost.output`, `thinkingLevelMap`.

## Design (build time, not runtime)

The worker, API and web images are built from the same commit, so the catalog of the installed pi
is known at build time. A generated file is simpler than a worker → API → UI path: the picker works
when the worker is offline, and Go can validate without a round trip.

1. **Generator** `agent-worker/scripts/gen-model-catalog.mjs` (`npm run gen:catalog`): reads the
   installed pi catalog for the Akmatori providers and writes the same JSON to
   `web/src/generated/model-catalog.json` and `internal/database/model_catalog.json`. Stable order,
   pretty-printed, so a pi bump gives a readable diff.
2. **Drift test** (worker vitest): runs the generator in memory and compares with both committed
   files. A pi bump fails CI until `npm run gen:catalog` is run and the diff reviewed.
3. **Go**: `//go:embed model_catalog.json`. `codexModels` comes from the catalog (no hand list).
   Curated defaults (`defaultModelsPerProvider`, `CodexDefaultModel`) must be in the catalog — Go
   test. `LLMSettings` API response gets `model_in_catalog` (also true for ids in the worker's
   `RETIRED_CATALOG_MODELS`, which keep a full spec — list mirrored in the JSON as `retired`).
4. **Web**: `llmModelSuggestions.ts` becomes an overlay: per provider, the curated ids with a tag
   (`Recommended`, `Fast`, `Budget`, `Most capable`) and a `hidden` list. The model select shows the
   overlay group first, then "All models" from the catalog (OpenRouter: a search box, 419 ids).
   Test: every overlay id is in the catalog. Thinking-level select offers only the levels the model
   supports. A saved model with `model_in_catalog=false` shows a warning ("not in this version's
   catalog: limits are guessed and cost shows 0").
5. **Docs/rules**: the bump procedure in `agent-worker-pi-sdk.md` gets "run `npm run gen:catalog`,
   review the diff, fix the overlay".

## Open questions

- Retired providers (nvidia, minimax, ant-ling): keep them in the JSON (existing keyed configs still
  edit their model) — yes, but no overlay.
- OpenRouter `:free` / `:tee` / `~*-latest` ids: show them; they are real ids.

## Codex review (2026-12-11, gpt-6.2-astra, reasoning high, read-only)

Verdict: request changes. All fixed in the same PR:
- P2: manual entry closed when the typed text matched a catalog id → explicit `manualEntry` state.
- P2: a model change could save a thinking level the model rejects (gpt-4.1 + medium) → a model or
  provider change clamps the level (`clampThinkingLevel`, nearest, ties lower); a saved level stays.
- P2: no search in the 400-id OpenRouter list → filter box (id or name) above 50 models; the
  selected model stays visible; the sorted list is cached per provider.
- P3: retired ids lost their thinking levels → `retired` is now full entries per provider (the
  worker's merged spec); the picker and the warning read it.
- P3: Codex showed per-token prices → "subscription"; the warning says "no catalog price" (an
  unlisted OpenRouter model can still report the billed cost).
- P3: a blank model counted as a catalog hit → `ModelInCatalog` is false for a blank non-custom model.
- P3: the Go default test accepted retired ids → it checks the live catalog only.
- Pre-existing: the new-config form started on `gpt-5.5`, not the Recommended model → it starts on
  `recommendedModel('openai')`.
Codex confirmed: both copies match the generator byte for byte, all 533 ids resolve, Docker build
contexts and the Go embed path include the files, Vite bundles the JSON.
