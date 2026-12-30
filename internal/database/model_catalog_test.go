package database

import "testing"

func TestCatalogLoads(t *testing.T) {
	c := Catalog()
	if c.PiVersion == "" {
		t.Fatal("pi_version is empty")
	}
	for _, p := range []LLMProvider{LLMProviderOpenAI, LLMProviderOpenAICodex, LLMProviderAnthropic, LLMProviderGoogle, LLMProviderOpenRouter} {
		if len(c.Providers[string(p)]) == 0 {
			t.Errorf("catalog has no models for %s", p)
		}
	}
}

// Curated defaults must be real catalog ids: a pi bump that drops one fails
// here after `npm run gen:catalog`.
func TestDefaultModelsAreInCatalog(t *testing.T) {
	for p, model := range defaultModelsPerProvider {
		if model == "" {
			continue
		}
		if !modelInLiveCatalog(p, model) {
			t.Errorf("default model %s/%s is not in pi's current catalog (model_catalog.json)", p, model)
		}
	}
	if !IsValidCodexModel(CodexDefaultModel) {
		t.Errorf("CodexDefaultModel %q is not in the openai-codex catalog", CodexDefaultModel)
	}
}

func TestModelInCatalog(t *testing.T) {
	cases := []struct {
		provider LLMProvider
		model    string
		want     bool
	}{
		{LLMProviderAnthropic, "claude-sonnet-5", true},
		{LLMProviderOpenAI, "o4-mini", true},    // retired: full spec in the worker
		{LLMProviderOpenAI, "gpt-5-mini", true}, // dropped in pi 1.12.0, retired spec
		{LLMProviderOpenAI, "gpt-5-pro", true},
		{LLMProviderOpenAI, "o3", true},
		{LLMProviderOpenRouter, "google/gemini-2.5-pro", true},
		{LLMProviderOpenAI, "gpt-does-not-exist", false},
		{LLMProviderCustom, "anything", true},
		{LLMProviderOpenAI, "", false},
	}
	for _, c := range cases {
		if got := ModelInCatalog(c.provider, c.model); got != c.want {
			t.Errorf("ModelInCatalog(%s, %q) = %v, want %v", c.provider, c.model, got, c.want)
		}
	}
}

func TestCodexModelsComeFromCatalog(t *testing.T) {
	ids := CodexModels()
	if len(ids) != len(Catalog().Providers[string(LLMProviderOpenAICodex)]) {
		t.Fatalf("CodexModels() = %d ids, catalog has %d", len(ids), len(Catalog().Providers["openai-codex"]))
	}
	for _, id := range []string{"gpt-6.2-sol", "gpt-6.2-astra", "gpt-6.1-terra"} {
		if !IsValidCodexModel(id) {
			t.Errorf("%s should be a valid Codex model on pi 1.9.1", id)
		}
	}
}
