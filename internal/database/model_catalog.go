package database

import (
	_ "embed"
	"encoding/json"
	"sort"
	"sync"
)

// model_catalog.json is generated from the worker's installed pi
// (`npm run gen:catalog` in agent-worker); a worker test fails when it drifts.
//
//go:embed model_catalog.json
var modelCatalogJSON []byte

// CatalogModel is one model of pi's built-in catalog.
type CatalogModel struct {
	ID             string   `json:"id"`
	Name           string   `json:"name"`
	Reasoning      bool     `json:"reasoning"`
	Input          []string `json:"input"`
	ContextWindow  int      `json:"context_window"`
	MaxTokens      int      `json:"max_tokens"`
	CostInput      float64  `json:"cost_input"`
	CostOutput     float64  `json:"cost_output"`
	ThinkingLevels []string `json:"thinking_levels"`
}

// ModelCatalog is the generated catalog: models per Akmatori provider, plus
// retired models (left pi's catalog, full spec kept in the worker).
type ModelCatalog struct {
	PiVersion string                    `json:"pi_version"`
	Providers map[string][]CatalogModel `json:"providers"`
	Retired   map[string][]CatalogModel `json:"retired"`
}

var (
	catalogOnce sync.Once
	catalog     ModelCatalog
	catalogIDs  map[string]bool // "provider/id", live catalog and retired
	liveIDs     map[string]bool // "provider/id", live catalog only
)

func loadCatalog() {
	catalogOnce.Do(func() {
		if err := json.Unmarshal(modelCatalogJSON, &catalog); err != nil {
			// The file is generated and tested; a broken one is a build bug.
			panic("database: invalid model_catalog.json: " + err.Error())
		}
		catalogIDs = make(map[string]bool)
		liveIDs = make(map[string]bool)
		for p, models := range catalog.Providers {
			for _, m := range models {
				catalogIDs[p+"/"+m.ID] = true
				liveIDs[p+"/"+m.ID] = true
			}
		}
		for p, models := range catalog.Retired {
			for _, m := range models {
				catalogIDs[p+"/"+m.ID] = true
			}
		}
	})
}

// Catalog returns the generated model catalog.
func Catalog() ModelCatalog {
	loadCatalog()
	return catalog
}

// ModelInCatalog reports whether the worker knows the model's real spec: it is
// in pi's catalog or in the worker's retired list. False means the worker
// synthesizes a spec (guessed limits, no catalog price). Always true for
// `custom`, which has no catalog. False for a blank model: the worker then
// substitutes a default that is not this provider's.
func ModelInCatalog(provider LLMProvider, model string) bool {
	if provider == LLMProviderCustom {
		return true
	}
	loadCatalog()
	return catalogIDs[string(provider)+"/"+model]
}

// modelInLiveCatalog reports whether pi's current catalog has the model
// (retired ids do not count).
func modelInLiveCatalog(provider LLMProvider, model string) bool {
	loadCatalog()
	return liveIDs[string(provider)+"/"+model]
}

// catalogModelIDs returns the sorted ids of one provider's catalog.
func catalogModelIDs(provider LLMProvider) []string {
	loadCatalog()
	models := catalog.Providers[string(provider)]
	ids := make([]string, 0, len(models))
	for _, m := range models {
		ids = append(ids, m.ID)
	}
	sort.Strings(ids)
	return ids
}
